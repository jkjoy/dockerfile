package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	reportLifetime = 10 * time.Minute
	requiredYes    = 4
)

type poll struct {
	ID     string `json:"id"`
	Closed bool   `json:"is_closed"`
}

type pollAnswer struct {
	PollID    string `json:"poll_id"`
	User      user   `json:"user"`
	VoterChat *chat  `json:"voter_chat"`
	Options   []int  `json:"option_ids"`
}

// Only the update loop accesses reports. Never retain the reported content.
type report struct {
	group, target, reporter   int64
	original, command, ballot int64
	action                    string
	threshold                 int
	expires                   time.Time
	yes                       map[int64]bool
}

func (b *bot) expireReports(now time.Time) {
	for id, r := range b.reports {
		if !now.Before(r.expires) {
			delete(b.reports, id)
		}
	}
}

func (b *bot) isReport(ctx context.Context, text string) bool {
	cmd := strings.TrimSpace(text)
	return cmd == "举报" || (strings.HasPrefix(cmd, "/") && len(strings.Fields(cmd)) == 1 && b.addressed(ctx, cmd) == "/report")
}

func (b *bot) eligible(ctx context.Context, group, id int64, target bool) bool {
	if id <= 0 {
		return false
	}
	member, err := b.lookupMember(ctx, group, id)
	if err != nil {
		log.Printf("chat=%d user=%d report skipped: %v", group, id, err)
		return false
	}
	switch member.Status {
	case "member":
		return true
	case "restricted":
		return member.IsMember
	case "administrator", "creator":
		return !target
	}
	return false
}

func (b *bot) reportNotice(ctx context.Context, m *message, text string) {
	var sent message
	err := b.api.call(ctx, "sendMessage", map[string]any{
		"chat_id": m.Chat.ID, "text": text,
		"reply_parameters": map[string]int64{"message_id": m.ID},
	}, &sent)
	if err != nil {
		log.Printf("chat=%d report notice: %v", m.Chat.ID, err)
	}
}

func (b *bot) startReport(ctx context.Context, m *message, p *groupPolicy) {
	group, target := m.Chat.ID, m.ReplyTo
	if p.DryRun {
		log.Printf("chat=%d message=%d report dry_run=true", group, m.ID)
		return
	}
	if target == nil {
		b.reportNotice(ctx, m, "请回复需要举报的原消息并发送 /report。")
		return
	}
	if target.Chat.ID != group || target.ID <= 0 || target.ID == m.ID || target.SenderChat != nil ||
		target.From.ID == m.From.ID || target.From.IsBot || target.From.ID <= 0 || p.exempt(target.From.ID) {
		return
	}
	b.expireReports(time.Now())
	for _, pending := range b.reports {
		if pending.group == group && (pending.original == target.ID || pending.reporter == m.From.ID) {
			return
		}
	}
	if target.Date > 0 && time.Since(time.Unix(target.Date, 0)) >= 48*time.Hour {
		b.reportNotice(ctx, m, "原消息已超过 Telegram 的 48 小时删除期限，请联系管理员处理。")
		return
	}
	if !b.eligible(ctx, group, m.From.ID, false) || !b.eligible(ctx, group, target.From.ID, true) {
		return
	}
	// Commit to the action shown to voters. A failed mute must not escalate to a ban.
	action := "mute"
	question := "是否删除原消息并禁言发送者，直到管理员解除禁言？"
	if m.Chat.Type == "group" {
		action = "ban"
		question = "是否删除原消息并将发送者移出本群？"
	}
	args := map[string]any{
		"chat_id":                 group,
		"reply_parameters":        map[string]int64{"message_id": target.ID},
		"question":                fmt.Sprintf("%s%d 分钟内满 %d 名群成员赞成即执行。", question, int(reportLifetime.Minutes()), p.Threshold),
		"options":                 []map[string]string{{"text": "赞成"}, {"text": "反对"}},
		"open_period":             int(reportLifetime.Seconds()),
		"protect_content":         true,
		"is_anonymous":            false,
		"allows_multiple_answers": false,
		"allows_revoting":         false,
		"allow_adding_options":    false,
		"shuffle_options":         false,
	}
	if m.IsTopic && m.ThreadID > 0 {
		args["message_thread_id"] = m.ThreadID
	}
	var sent struct {
		ID   int64 `json:"message_id"`
		Poll poll  `json:"poll"`
	}
	if err := b.api.call(ctx, "sendPoll", args, &sent); err != nil {
		log.Printf("chat=%d report: %v", group, err)
		return
	}
	if sent.Poll.ID == "" || sent.Poll.Closed || sent.ID <= 0 {
		log.Printf("chat=%d report: invalid poll response", group)
		return
	}
	if b.reports == nil {
		b.reports = make(map[string]*report)
	}
	b.reports[sent.Poll.ID] = &report{
		group: group, target: target.From.ID, reporter: m.From.ID,
		original: target.ID, command: m.ID, ballot: sent.ID,
		action: action, threshold: p.Threshold,
		expires: time.Now().Add(reportLifetime), yes: make(map[int64]bool),
	}
}

func (b *bot) vote(ctx context.Context, answer *pollAnswer) {
	r := b.reports[answer.PollID]
	if r == nil || !time.Now().Before(r.expires) {
		return
	}
	p, ok := b.policy(r.group)
	if !ok || p.Disabled || p.DryRun || p.ReportsOff || p.exempt(r.target) {
		delete(b.reports, answer.PollID)
		return
	}
	id := answer.User.ID
	if answer.VoterChat != nil || answer.User.IsBot || id <= 0 || id == r.target {
		return
	}
	// Only individual answers let us verify the voter belongs to this group.
	if len(answer.Options) != 1 || answer.Options[0] != 0 {
		delete(r.yes, id)
		return
	}
	if r.yes[id] || !b.eligible(ctx, r.group, id, false) {
		return
	}
	r.yes[id] = true
	if len(r.yes) < r.threshold {
		return
	}

	delete(b.reports, answer.PollID)
	var stopped poll
	if err := b.api.call(ctx, "stopPoll", map[string]any{"chat_id": r.group, "message_id": r.ballot}, &stopped); err != nil {
		log.Printf("chat=%d report: %v", r.group, err)
	}
	// Roles can change while voting. Recheck before any moderation action.
	if !b.eligible(ctx, r.group, r.target, true) {
		return
	}
	result := event{At: time.Now().Unix(), User: r.target, Reason: "report", Action: r.action}
	result.Success = b.restrictMember(ctx, r.group, r.target, r.action)
	result.Deleted = b.deleteMessage(ctx, r.group, r.original)
	b.deleteMessage(ctx, r.group, r.command)
	b.record(r.group, result)
	log.Printf("chat=%d user=%d message=%d report approved=%d action=%s success=%t", r.group, r.target, r.original, len(r.yes), r.action, result.Success)
}
