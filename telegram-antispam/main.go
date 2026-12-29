package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type chat struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

func (c chat) isGroup() bool {
	return c.ID < 0 && (c.Type == "group" || c.Type == "supergroup")
}

type user struct {
	ID    int64  `json:"id"`
	IsBot bool   `json:"is_bot"`
	Name  string `json:"first_name"`
}

type entity struct {
	Type   string `json:"type"`
	URL    string `json:"url"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
}

type message struct {
	ID              int64     `json:"message_id"`
	ThreadID        int64     `json:"message_thread_id"`
	IsTopic         bool      `json:"is_topic_message"`
	Date            int64     `json:"date"`
	Chat            chat      `json:"chat"`
	From            user      `json:"from"`
	SenderChat      *chat     `json:"sender_chat"`
	ReplyTo         *message  `json:"reply_to_message"`
	ForwardOrigin   *struct{} `json:"forward_origin"`
	Text            string    `json:"text"`
	Entities        []entity  `json:"entities"`
	Caption         string    `json:"caption"`
	CaptionEntities []entity  `json:"caption_entities"`
}

type chatMember struct {
	User        user   `json:"user"`
	Status      string `json:"status"`
	IsMember    bool   `json:"is_member"`
	CanDelete   bool   `json:"can_delete_messages"`
	CanRestrict bool   `json:"can_restrict_members"`
}

type update struct {
	ID            int64          `json:"update_id"`
	Message       *message       `json:"message"`
	EditedMessage *message       `json:"edited_message"`
	Poll          *poll          `json:"poll"`
	PollAnswer    *pollAnswer    `json:"poll_answer"`
	Callback      *callbackQuery `json:"callback_query"`
	Member        *membership    `json:"chat_member"`
	MyChatMember  *struct {
		Chat chat       `json:"chat"`
		New  chatMember `json:"new_chat_member"`
	} `json:"my_chat_member"`
}

type bot struct {
	adminState
	config   config
	api      telegram
	username string
	reports  map[string]*report
	joins    map[joinKey]challenge
}

func (b *bot) handle(ctx context.Context, u update) {
	if u.Member != nil {
		b.membershipChanged(ctx, u.Member)
		return
	}
	if u.Callback != nil {
		if strings.HasPrefix(u.Callback.Data, "join:") {
			b.answerJoin(ctx, u.Callback)
			return
		}
		b.callback(ctx, u.Callback)
		return
	}
	if u.Poll != nil {
		if u.Poll.Closed {
			delete(b.reports, u.Poll.ID)
		}
		return
	}
	if u.PollAnswer != nil {
		b.vote(ctx, u.PollAnswer)
		return
	}
	if change := u.MyChatMember; change != nil {
		if !change.Chat.isGroup() || !b.allowed(change.Chat.ID) {
			return
		}
		b.track(change.Chat, change.New.Status)
		if change.New.Status != "administrator" || !change.New.CanRestrict {
			b.cancelJoins(ctx, change.Chat.ID, true)
		}
		log.Printf("chat=%d bot_status=%s can_delete=%t can_restrict=%t", change.Chat.ID,
			change.New.Status, change.New.CanDelete, change.New.CanRestrict)
		return
	}
	m := u.Message
	if m == nil {
		m = u.EditedMessage
	}
	if m == nil || m.ID <= 0 || m.SenderChat != nil || m.From.IsBot || m.From.ID <= 0 {
		return
	}
	group, sender := m.Chat.ID, m.From.ID
	if m.Chat.isGroup() && b.allowed(group) {
		b.track(m.Chat, "")
	} else if m.Chat.Type != "private" || group != sender {
		return
	}
	fresh := u.Message != nil && m.ForwardOrigin == nil
	if fresh && b.command(ctx, m) {
		return
	}
	if !m.Chat.isGroup() {
		return
	}
	p, ok := b.policy(group)
	if !ok || p.Disabled {
		return
	}
	if fresh && b.isReport(ctx, m.Text) {
		if !p.ReportsOff {
			b.startReport(ctx, m, p)
		}
		return
	}
	if p.exempt(sender) {
		return
	}
	reason := "blacklist"
	if !p.blocked(sender) {
		reason = p.rules.checkContent(m.Text, m.Entities)
		if reason == "" {
			reason = p.rules.checkContent(m.Caption, m.CaptionEntities)
		}
	}
	if reason == "" {
		return
	}

	label := fmt.Sprintf("chat=%d user=%d message=%d rule=%s", group, sender, m.ID, reason)
	member, err := b.lookupMember(ctx, group, sender)
	if err != nil {
		log.Printf("%s skipped: %v", label, err)
		return
	}
	switch member.Status {
	case "member", "restricted", "left", "kicked":
		// Spammers may leave immediately after posting. Still block re-entry.
	default:
		log.Printf("%s skipped: status=%s", label, member.Status)
		return
	}
	if p.DryRun {
		log.Printf("%s dry_run=true", label)
		return
	}

	result := event{At: time.Now().Unix(), User: sender, Reason: reason, Action: p.Action}
	if member.Status == "kicked" || (m.Chat.Type == "group" && result.Action == "mute") {
		result.Action = "delete"
	}
	// A message may already be gone. Its deletion must not gate the sanction.
	result.Deleted = b.deleteMessage(ctx, group, m.ID)
	result.Success = result.Deleted
	if result.Action != "delete" {
		result.Success = b.restrictMember(ctx, group, sender, result.Action)
	}
	b.record(group, result)
	if result.Action == "ban" {
		log.Printf("%s deleted=%t banned=%t", label, result.Deleted, result.Success)
	} else {
		log.Printf("%s deleted=%t action=%s success=%t", label, result.Deleted, result.Action, result.Success)
	}
}

func (b *bot) deleteMessage(ctx context.Context, group, id int64) bool {
	err := b.api.call(ctx, "deleteMessage", map[string]any{"chat_id": group, "message_id": id}, nil)
	if err != nil {
		log.Printf("chat=%d message=%d %v", group, id, err)
	}
	return err == nil
}

func (b *bot) restrictMember(ctx context.Context, group, id int64, action string) bool {
	args := map[string]any{"chat_id": group, "user_id": id}
	var method string
	switch action {
	case "ban":
		method = "banChatMember"
	case "mute":
		method = "restrictChatMember"
		args["permissions"] = map[string]bool{"can_send_messages": false}
		args["use_independent_chat_permissions"] = true
	default:
		return false
	}
	err := b.api.call(ctx, method, args, nil)
	if err != nil {
		log.Printf("chat=%d user=%d %v", group, id, err)
	}
	return err == nil
}

func (b *bot) addressed(ctx context.Context, text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return ""
	}
	name, recipient, tagged := strings.Cut(strings.Fields(text)[0], "@")
	if len(name) == 1 || (tagged && recipient == "") {
		return ""
	}
	if tagged {
		if b.username == "" {
			var me struct{ Username string }
			if err := b.api.call(ctx, "getMe", map[string]any{}, &me); err != nil {
				log.Printf("command: %v", err)
				return ""
			}
			b.username = me.Username
		}
		if !strings.EqualFold(recipient, b.username) {
			return ""
		}
	}
	return strings.ToLower(name)
}

func (b *bot) lookupMember(ctx context.Context, group, id int64) (chatMember, error) {
	var member chatMember
	if err := b.api.call(ctx, "getChatMember", map[string]any{"chat_id": group, "user_id": id}, &member); err != nil {
		return chatMember{}, err
	}
	if member.User.ID != id || member.User.IsBot {
		return chatMember{}, fmt.Errorf("getChatMember: unexpected user")
	}
	return member, nil
}

func (b *bot) run(ctx context.Context) error {
	var offset int64
	for ctx.Err() == nil {
		b.expireReports(time.Now())
		var batch []update
		err := b.api.call(ctx, "getUpdates", map[string]any{
			"offset": offset, "timeout": b.pollSeconds(time.Now()), "limit": 20,
			"allowed_updates": []string{"message", "edited_message", "my_chat_member", "poll", "poll_answer", "callback_query", "chat_member"},
		}, &batch)
		if err != nil {
			return err
		}
		received := time.Now()
		for _, u := range batch {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.handle(ctx, u)
			offset = u.ID + 1
		}
		if len(batch) < 20 {
			b.expireJoins(ctx, received)
		}
	}
	return ctx.Err()
}

func main() {
	c, err := readConfig()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b := bot{config: c, api: newTelegram(c.token)}
	if err := b.initAdmin(ctx); err != nil {
		log.Fatal(err)
	}
	defer b.db.close()
	if err := b.restoreJoins(); err != nil {
		log.Fatal(err)
	}
	log.Printf("Telegram antispam started: dry_run=%t builtin_rules=%t keywords=%d regex=%d",
		c.dryRun, c.rules.builtin, len(c.rules.keywords), len(c.rules.patterns))
	if err := b.run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
