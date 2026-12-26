package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

type chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

func (c chat) isGroup() bool {
	return c.ID < 0 && (c.Type == "group" || c.Type == "supergroup")
}

type user struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot"`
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
	ID            int64       `json:"update_id"`
	Message       *message    `json:"message"`
	EditedMessage *message    `json:"edited_message"`
	Poll          *poll       `json:"poll"`
	PollAnswer    *pollAnswer `json:"poll_answer"`
	MyChatMember  *struct {
		Chat chat       `json:"chat"`
		New  chatMember `json:"new_chat_member"`
	} `json:"my_chat_member"`
}

type bot struct {
	config   config
	api      telegram
	username string
	reports  map[string]*report
}

func (b *bot) handle(ctx context.Context, u update) {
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
	if change := u.MyChatMember; change != nil && change.Chat.isGroup() {
		log.Printf("chat=%d bot_status=%s can_delete=%t can_restrict=%t", change.Chat.ID,
			change.New.Status, change.New.CanDelete, change.New.CanRestrict)
		return
	}
	m := u.Message
	if m == nil {
		m = u.EditedMessage
	}
	if m == nil || !m.Chat.isGroup() || m.ID <= 0 || m.SenderChat != nil || m.From.IsBot || m.From.ID <= 0 {
		return
	}
	group, sender := m.Chat.ID, m.From.ID
	if len(b.config.chats) != 0 && !b.config.chats[group] {
		return
	}
	if u.Message != nil && m.ForwardOrigin == nil && b.isReport(ctx, m.Text) {
		b.startReport(ctx, m)
		return
	}
	if b.config.exempt[sender] {
		return
	}
	reason := b.config.rules.checkContent(m.Text, m.Entities)
	if reason == "" {
		reason = b.config.rules.checkContent(m.Caption, m.CaptionEntities)
	}
	if reason == "" {
		return
	}

	event := fmt.Sprintf("chat=%d user=%d message=%d rule=%s", group, sender, m.ID, reason)
	memberArgs := map[string]any{"chat_id": group, "user_id": sender}
	member, err := b.lookupMember(ctx, group, sender)
	if err != nil {
		log.Printf("%s skipped: %v", event, err)
		return
	}
	switch member.Status {
	case "member", "restricted", "left", "kicked":
		// Spammers may leave immediately after posting. Still block re-entry.
	default:
		log.Printf("%s skipped: status=%s", event, member.Status)
		return
	}
	if b.config.dryRun {
		log.Printf("%s dry_run=true", event)
		return
	}

	// A message may already be gone. Its deletion must not gate the ban.
	deleteErr := b.api.call(ctx, "deleteMessage", map[string]any{"chat_id": group, "message_id": m.ID}, nil)
	if deleteErr != nil {
		log.Printf("%s %v", event, deleteErr)
	}
	if member.Status == "kicked" {
		log.Printf("%s deleted=%t already_banned=true", event, deleteErr == nil)
		return
	}
	banErr := b.api.call(ctx, "banChatMember", memberArgs, nil)
	if banErr != nil {
		log.Printf("%s %v", event, banErr)
	}
	log.Printf("%s deleted=%t banned=%t", event, deleteErr == nil, banErr == nil)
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
			"offset": offset, "timeout": 45, "limit": 20,
			"allowed_updates": []string{"message", "edited_message", "my_chat_member", "poll", "poll_answer"},
		}, &batch)
		if err != nil {
			return err
		}
		for _, u := range batch {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.handle(ctx, u)
			offset = u.ID + 1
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
	log.Printf("Telegram antispam started: dry_run=%t builtin_rules=%t keywords=%d regex=%d",
		c.dryRun, c.rules.builtin, len(c.rules.keywords), len(c.rules.patterns))
	if err := b.run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
