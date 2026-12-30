package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type message struct {
	ID   int64 `json:"message_id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	SenderChat struct {
		ID int64 `json:"id"`
	} `json:"sender_chat"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text          string `json:"text"`
	MigrateToChat int64  `json:"migrate_to_chat_id"`
}

type update struct {
	ID       int64 `json:"update_id"`
	Message  message
	Callback *struct {
		ID      string
		From    struct{ ID int64 }
		Message message
		Data    string
	} `json:"callback_query"`
	isAdmin     bool
	botUsername string
}

func isPrivateChat(chatType string, chatID int64) bool {
	return chatType == "private" && chatID > 0
}

func isGroupChat(chatType string, chatID int64) bool {
	return (chatType == "group" || chatType == "supergroup") && chatID < 0
}

func (b *bot) handle(u update) reply {
	if q := u.Callback; q != nil {
		m := q.Message
		if q.ID == "" || m.ID <= 0 {
			return reply{}
		}
		if isPrivateChat(m.Chat.Type, m.Chat.ID) {
			if q.From.ID != m.Chat.ID || !b.canUse(m.Chat.ID) {
				return reply{}
			}
			return b.callback(m.Chat.ID, q.Data)
		}
		if isGroupChat(m.Chat.Type, m.Chat.ID) {
			if !u.isAdmin {
				return reply{alert: "仅限群主和群管理员操作。"}
			}
			if !b.canUseGroup(m.Chat.ID, q.From.ID) {
				return reply{alert: "没有使用此机器人的权限。"}
			}
			return b.callback(m.Chat.ID, q.Data)
		}
		return reply{}
	}

	m := u.Message
	if m.MigrateToChat < 0 && m.Chat.ID < 0 {
		b.migrateChat(m.Chat.ID, m.MigrateToChat)
		return reply{}
	}
	if m.Text == "" {
		return reply{}
	}
	if isPrivateChat(m.Chat.Type, m.Chat.ID) {
		if !b.canUse(m.Chat.ID) {
			return reply{}
		}
		return b.command(m.Chat.ID, m.Text)
	}
	if isGroupChat(m.Chat.Type, m.Chat.ID) {
		cmd, arg, explicit := parseGroupCommand(m.Text, u.botUsername)
		if cmd == "" {
			return reply{}
		}
		if !u.isAdmin {
			if explicit || (cmd != "/start" && cmd != "/help") {
				return reply{text: "仅限群主和群管理员操作。"}
			}
			return reply{}
		}
		actorID := m.From.ID
		if m.SenderChat.ID == m.Chat.ID {
			actorID = 0
		}
		if !b.canUseGroup(m.Chat.ID, actorID) {
			return reply{}
		}
		return b.execCommand(m.Chat.ID, cmd, arg, true)
	}
	return reply{}
}

type response struct {
	OK         bool
	Code       int `json:"error_code"`
	Parameters struct {
		Retry         int   `json:"retry_after"`
		MigrateToChat int64 `json:"migrate_to_chat_id"`
	}
	Result json.RawMessage
}

type telegram string

var apiClient = &http.Client{
	Timeout:       60 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (api telegram) call(method string, args any) response {
	data, err := json.Marshal(args)
	must(err)
	res, err := apiClient.Post(string(api)+method, "application/json", bytes.NewReader(data))
	if err != nil {
		// Network errors can contain the bot token.
		return response{}
	}
	defer res.Body.Close()
	var r response
	if json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&r) != nil {
		return response{}
	}
	return r
}

func (api telegram) send(chat, editID int64, out reply) response {
	args := map[string]any{
		"chat_id": chat, "text": out.text, "link_preview_options": map[string]bool{"is_disabled": true},
	}
	if len(out.keyboard) > 0 {
		args["reply_markup"] = map[string]any{"inline_keyboard": out.keyboard}
	}
	if editID != 0 {
		args["message_id"] = editID
		return api.call("editMessageText", args)
	}
	return api.call("sendMessage", args)
}

func (api telegram) getBotUsername() string {
	r := api.call("getMe", map[string]any{})
	if !r.OK {
		return ""
	}
	var me struct {
		Username string `json:"username"`
	}
	if json.Unmarshal(r.Result, &me) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(me.Username))
}

func (api telegram) isGroupAdmin(chatID, userID int64) bool {
	if chatID >= 0 || userID <= 0 {
		return false
	}
	r := api.call("getChatMember", map[string]any{"chat_id": chatID, "user_id": userID})
	if !r.OK {
		log.Printf("Telegram getChatMember failed (code %d)", r.Code)
		return false
	}
	var member struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(r.Result, &member) != nil {
		return false
	}
	return member.Status == "creator" || member.Status == "administrator"
}

func (api telegram) respond(u update, out reply) {
	chat, editID := u.Message.Chat.ID, int64(0)
	if q := u.Callback; q != nil {
		// Acknowledge even ignored buttons so Telegram stops the loading indicator.
		ack := map[string]any{"callback_query_id": q.ID}
		if out.alert != "" {
			ack["text"] = out.alert
			ack["show_alert"] = true
		}
		if r := api.call("answerCallbackQuery", ack); !r.OK {
			log.Printf("Telegram answerCallbackQuery failed (code %d)", r.Code)
		}
		chat, editID = q.Message.Chat.ID, q.Message.ID
	}
	if out.text != "" {
		if r := api.send(chat, editID, out); !r.OK {
			log.Printf("Telegram reply failed (code %d)", r.Code)
		}
	}
}

func (api telegram) listen(in chan<- update, replies <-chan reply) {
	botUsername := api.getBotUsername()
	go api.registerCommands()
	var offset int64
	for {
		r := api.call("getUpdates", map[string]any{
			"offset": offset, "timeout": 45, "limit": 20, "allowed_updates": []string{"message", "callback_query"},
		})
		var updates []update
		if !r.OK || json.Unmarshal(r.Result, &updates) != nil {
			log.Printf("Telegram getUpdates failed (code %d), retrying", r.Code)
			time.Sleep(time.Duration(max(10, r.Parameters.Retry)) * time.Second)
			continue
		}
		for _, u := range updates {
			offset = u.ID + 1
			u.botUsername = botUsername
			if q := u.Callback; q != nil {
				if isGroupChat(q.Message.Chat.Type, q.Message.Chat.ID) {
					u.isAdmin = api.isGroupAdmin(q.Message.Chat.ID, q.From.ID)
				}
			} else if isGroupChat(u.Message.Chat.Type, u.Message.Chat.ID) {
				if cmd, _, _ := parseGroupCommand(u.Message.Text, botUsername); cmd != "" {
					if u.Message.SenderChat.ID == u.Message.Chat.ID {
						u.isAdmin = true
					} else {
						u.isAdmin = api.isGroupAdmin(u.Message.Chat.ID, u.Message.From.ID)
					}
				}
			}
			in <- u
			api.respond(u, <-replies)
		}
	}
}

type check struct {
	f        *feed
	snapshot snapshot
	err      error
}

type delivery struct {
	f      *feed
	chat   int64
	cursor int
	result response
}

type discovery struct {
	chat     int64
	statusID int64
	inputURL string
	result   discoveredFeed
	err      error
}

func (b *bot) delivered(d delivery) {
	f := d.f
	cursor, ok := f.Users[d.chat]
	if !ok || b.feeds[f.ID] != f || cursor != d.cursor {
		return
	}
	r := d.result
	switch {
	case r.OK:
		f.Users[d.chat]++
		cooldown := time.Second
		if d.chat < 0 {
			cooldown = 3 * time.Second
		}
		b.after[d.chat] = time.Now().Add(cooldown)
	case r.Parameters.MigrateToChat < 0:
		b.migrateChat(d.chat, r.Parameters.MigrateToChat)
		return
	case r.Code == 403:
		delete(f.Users, d.chat)
		delete(b.after, d.chat)
	default:
		log.Printf("Telegram notification failed (code %d), retrying", r.Code)
		b.after[d.chat] = time.Now().Add(time.Duration(max(30, r.Parameters.Retry)) * time.Second)
		return
	}
	b.save(f)
}

func (b *bot) run(api telegram, interval time.Duration) {
	in, replies := make(chan update), make(chan reply)
	go api.listen(in, replies)
	checked, sent, discovered := make(chan check), make(chan delivery), make(chan discovery)
	checking, sending, discovering := 0, false, 0
	discoverByChat := make(map[int64]int)
	discoverFn := b.discover
	if discoverFn == nil {
		discoverFn = discoverFeed
	}
	var nextSend time.Time
	// Only this loop mutates state. Network workers get immutable request values.
	for {
		now := time.Now()
		wake := now.Add(time.Hour)
		for _, f := range b.feeds {
			active := false
			for chat, cursor := range f.Users {
				if !b.canDeliver(chat) {
					continue
				}
				active = true
				if sending || cursor >= f.Total {
					continue
				}
				when := b.after[chat]
				if nextSend.After(when) {
					when = nextSend
				}
				if when.After(now) {
					if when.Before(wake) {
						wake = when
					}
					continue
				}
				sending = true
				index := cursor - (f.Total - len(f.Pending))
				go func(text string) {
					sent <- delivery{f, chat, cursor, api.send(chat, 0, reply{text: text})}
				}(f.Pending[index])
			}
			if !active || f.checking || checking >= 2 {
				continue
			}
			if f.due.After(now) {
				if f.due.Before(wake) {
					wake = f.due
				}
				continue
			}
			checking++
			f.checking = true
			go func(raw, etag, modified string) {
				s, err := fetch(raw, etag, modified)
				checked <- check{f, s, err}
			}(f.URL, f.ETag, f.Modified)
		}
		select {
		case u := <-in:
			if chat, raw, ok := b.addRequest(u); ok {
				if discovering >= 4 || discoverByChat[chat] >= 2 {
					replies <- menu("正在识别其他订阅地址，请稍候再试。")
					continue
				}
				discovering++
				discoverByChat[chat]++
				replies <- reply{}
				go func(chat int64, raw string) {
					var statusID int64
					if r := api.send(chat, 0, reply{text: "🔍 正在识别订阅地址…\n" + clean(raw, 180)}); r.OK {
						var sentMsg struct {
							ID int64 `json:"message_id"`
						}
						if json.Unmarshal(r.Result, &sentMsg) == nil {
							statusID = sentMsg.ID
						}
					}
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					res, err := discoverFn(ctx, raw)
					cancel()
					discovered <- discovery{chat: chat, statusID: statusID, inputURL: raw, result: res, err: err}
				}(chat, raw)
				continue
			}
			replies <- b.handle(u)
		case d := <-discovered:
			discovering--
			if n := discoverByChat[d.chat] - 1; n <= 0 {
				delete(discoverByChat, d.chat)
			} else {
				discoverByChat[d.chat] = n
			}
			out := b.finishDiscovery(d, interval)
			go func(chat, editID int64, out reply) {
				if editID != 0 {
					if r := api.send(chat, editID, out); r.OK {
						return
					}
				}
				if r := api.send(chat, 0, out); !r.OK {
					log.Printf("Telegram discovery reply failed (code %d)", r.Code)
				}
			}(d.chat, d.statusID, out)
		case c := <-checked:
			checking--
			f := c.f
			if b.feeds[f.ID] != f {
				continue
			}
			f.checking = false
			if c.err != nil {
				f.due = time.Now().Add(interval << min(f.failures, 4))
				f.failures++
				if !f.Failed {
					log.Printf("feed #%d unavailable, retrying", f.ID)
					f.Failed = true
					b.save(f)
				}
			} else {
				f.failures = 0
				f.due = time.Now().Add(interval)
				if f.apply(c.snapshot) {
					b.save(f)
				}
			}
		case d := <-sent:
			sending = false
			nextSend = time.Now().Add(50 * time.Millisecond)
			b.delivered(d)
		case <-time.After(time.Until(wake)):
		}
	}
}

func main() {
	token := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	if token == "" || strings.ContainsAny(token, "/?# \r\n\t") {
		log.Fatal("Set TELEGRAM_BOT_TOKEN")
	}
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "data"
	}
	seconds := 300
	if v := os.Getenv("CHECK_INTERVAL"); v != "" {
		seconds, _ = strconv.Atoi(v)
		if seconds < 60 || seconds > 86400 {
			log.Fatal("CHECK_INTERVAL must be 60..86400 seconds")
		}
	}
	allowed := make(map[int64]bool)
	if v := strings.TrimSpace(os.Getenv("ALLOWED_USERS")); v != "" {
		for _, s := range strings.Split(v, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
			if err != nil || id == 0 {
				log.Fatal("ALLOWED_USERS must be comma-separated Telegram user or group IDs")
			}
			allowed[id] = true
		}
	}
	b := load(dir, allowed)
	log.Printf("Monitoring %d feeds, interval %ds", len(b.feeds), seconds)
	b.run(telegram("https://api.telegram.org/bot"+token+"/"), time.Duration(seconds)*time.Second)
}
