package main

import (
	"bytes"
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
	Chat struct {
		ID   int64
		Type string
	}
	Text string
}

type response struct {
	OK         bool
	Code       int `json:"error_code"`
	Parameters struct {
		Retry int `json:"retry_after"`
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

func (api telegram) send(chat int64, text string) response {
	return api.call("sendMessage", map[string]any{
		"chat_id": chat, "text": text, "link_preview_options": map[string]bool{"is_disabled": true},
	})
}

func (api telegram) listen(in chan<- message, replies <-chan string) {
	var offset int64
	for {
		r := api.call("getUpdates", map[string]any{
			"offset": offset, "timeout": 45, "limit": 20, "allowed_updates": []string{"message"},
		})
		var updates []struct {
			ID      int64 `json:"update_id"`
			Message message
		}
		if !r.OK || json.Unmarshal(r.Result, &updates) != nil {
			log.Printf("Telegram getUpdates failed (code %d), retrying", r.Code)
			time.Sleep(time.Duration(max(10, r.Parameters.Retry)) * time.Second)
			continue
		}
		for _, u := range updates {
			offset = u.ID + 1
			m := u.Message
			if m.Chat.Type != "private" || m.Chat.ID <= 0 || m.Text == "" {
				continue
			}
			in <- m
			if text := <-replies; text != "" {
				if r := api.send(m.Chat.ID, text); !r.OK {
					log.Printf("Telegram reply failed (code %d)", r.Code)
				}
			}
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
		b.after[d.chat] = time.Now().Add(time.Second)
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
	in, replies := make(chan message), make(chan string)
	go api.listen(in, replies)
	checked, sent := make(chan check), make(chan delivery)
	checking, sending := 0, false
	var nextSend time.Time
	// Only this loop mutates state. Network workers get immutable request values.
	for {
		now := time.Now()
		wake := now.Add(time.Hour)
		for _, f := range b.feeds {
			active := false
			for chat, cursor := range f.Users {
				if !b.canUse(chat) {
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
					sent <- delivery{f, chat, cursor, api.send(chat, text)}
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
		case m := <-in:
			if b.canUse(m.Chat.ID) {
				replies <- b.command(m.Chat.ID, m.Text)
			} else {
				replies <- ""
			}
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
			if err != nil || id <= 0 {
				log.Fatal("ALLOWED_USERS must be comma-separated Telegram user IDs")
			}
			allowed[id] = true
		}
	}
	b := load(dir, allowed)
	log.Printf("Monitoring %d feeds, interval %ds", len(b.feeds), seconds)
	b.run(telegram("https://api.telegram.org/bot"+token+"/"), time.Duration(seconds)*time.Second)
}
