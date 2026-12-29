package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"html"
	"log"
	"math"
	random "math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
)

type membership struct {
	Chat chat       `json:"chat"`
	Date int64      `json:"date"`
	Old  chatMember `json:"old_chat_member"`
	New  chatMember `json:"new_chat_member"`
}

type joinKey struct{ group, uid int64 }
type challenge struct {
	message  int64
	nonce    string
	correct  int
	deadline time.Time
}

func (b *bot) restoreJoins() error {
	rows, err := b.db.db.Query(`SELECT chat_id, user_id, message_id, nonce, correct, deadline FROM join_checks`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b.joins = make(map[joinKey]challenge)
	for rows.Next() {
		var k joinKey
		var q challenge
		var ms int64
		if err := rows.Scan(&k.group, &k.uid, &q.message, &q.nonce, &q.correct, &ms); err != nil {
			return err
		}
		q.deadline = time.UnixMilli(ms)
		b.joins[k] = q
	}
	return rows.Err()
}

func (b *bot) verifyJoin(k joinKey) bool {
	if !b.known[k.group].isGroup() || b.config.owners[k.uid] {
		return false
	}
	p, ok := b.policy(k.group)
	return ok && !p.Disabled && !p.DryRun && !p.JoinOff && !p.exempt(k.uid)
}

func (b *bot) membershipChanged(ctx context.Context, change *membership) {
	c, member := change.Chat, change.New
	u := member.User
	if !c.isGroup() || !b.allowed(c.ID) || u.IsBot || u.ID <= 0 || change.Old.User.ID != u.ID {
		return
	}
	k := joinKey{c.ID, u.ID}
	if member.Status != "member" && !(member.Status == "restricted" && member.IsMember) {
		b.clearJoin(ctx, k)
		return
	}
	old := change.Old
	if old.Status != "left" && old.Status != "kicked" && !(old.Status == "restricted" && !old.IsMember) {
		return
	}
	if _, pending := b.joins[k]; pending || time.Since(time.Unix(change.Date, 0)) > time.Minute {
		return
	}
	b.track(c, "")
	if !b.verifyJoin(k) {
		return
	}
	a, d := random.IntN(15)+2, random.IntN(9)+2
	result, op := a+d, "+"
	if a > d && random.IntN(2) == 0 {
		result, op = a-d, "−"
	}
	q := challenge{nonce: rand.Text()}
	answers := []int{result}
	for len(answers) < 4 {
		n := random.IntN(28) + 1
		if !slices.Contains(answers, n) {
			answers = append(answers, n)
		}
	}
	var buttons []map[string]string
	for i, j := range random.Perm(4) {
		if j == 0 {
			q.correct = i
		}
		buttons = append(buttons, map[string]string{"text": strconv.Itoa(answers[j]), "callback_data": fmt.Sprintf("join:%s:%d", q.nonce, i)})
	}
	name := html.EscapeString(short(u.Name, 40))
	if name == "" {
		name = "新成员"
	}
	text := fmt.Sprintf("🧮 <a href=\"tg://user?id=%d\">%s</a>，请在 60 秒内点选正确答案：\n\n<b>%d %s %d = ?</b>\n\n仅本人可答。答错或超时将移出本群，可重新加入。", u.ID, name, a, op, d)
	var sent message
	args := map[string]any{"chat_id": c.ID, "text": text, "parse_mode": "HTML", "reply_markup": map[string]any{"inline_keyboard": [][]map[string]string{buttons}}}
	if err := b.api.call(ctx, "sendMessage", args, &sent); err != nil || sent.ID <= 0 || sent.Chat.ID != c.ID {
		log.Printf("chat=%d verification not delivered: %v", c.ID, err)
		return
	}
	q.message, q.deadline = sent.ID, time.Now().Add(time.Minute)
	_, err := b.db.db.Exec(`INSERT INTO join_checks(chat_id,user_id,message_id,nonce,correct,deadline) VALUES(?,?,?,?,?,?)`, c.ID, u.ID, q.message, q.nonce, q.correct, q.deadline.UnixMilli())
	if err != nil {
		log.Printf("save verification: %v", err)
		b.deleteMessage(ctx, c.ID, sent.ID)
		return
	}
	if b.joins == nil {
		b.joins = make(map[joinKey]challenge)
	}
	b.joins[k] = q
}

func (b *bot) clearJoin(ctx context.Context, k joinKey) bool {
	q, ok := b.joins[k]
	if !ok {
		return false
	}
	delete(b.joins, k)
	_, err := b.db.db.Exec(`DELETE FROM join_checks WHERE chat_id=? AND user_id=?`, k.group, k.uid)
	if err != nil {
		log.Printf("clear verification: %v", err)
	}
	// A moderator may have removed the question before the user could answer.
	return b.allowed(k.group) && b.deleteMessage(ctx, k.group, q.message) && err == nil
}

func (b *bot) cancelJoins(ctx context.Context, group int64, all bool) {
	for k := range b.joins {
		if k.group == group && (all || !b.verifyJoin(k)) {
			b.clearJoin(ctx, k)
		}
	}
}

func (b *bot) answerJoin(ctx context.Context, cb *callbackQuery) {
	ack := func(text string) {
		if err := b.api.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": cb.ID, "text": text}, nil); err != nil {
			log.Printf("verification callback: %v", err)
		}
	}
	m := cb.Message
	if m == nil || !m.Chat.isGroup() || cb.From.IsBot {
		ack("验证已失效。")
		return
	}
	k := joinKey{m.Chat.ID, cb.From.ID}
	q, ok := b.joins[k]
	choice, matched := strings.CutPrefix(cb.Data, "join:"+q.nonce+":")
	if !ok || q.message != m.ID || !matched || len(choice) != 1 || choice[0] < '0' || choice[0] > '3' {
		ack("仅新成员本人可回答自己的当前题目。")
		return
	}
	if !b.verifyJoin(k) {
		ack("本次验证已取消。")
		b.clearJoin(ctx, k)
		return
	}
	switch {
	case !time.Now().Before(q.deadline):
		ack("验证超时，可重新加入。")
		b.failJoin(ctx, k, "验证超时")
	case int(choice[0]-'0') == q.correct:
		ack("✅ 验证通过，欢迎加入！")
		b.clearJoin(ctx, k)
	default:
		ack("答案错误，可重新加入。")
		b.failJoin(ctx, k, "答题错误")
	}
}

func (b *bot) failJoin(ctx context.Context, k joinKey, reason string) {
	if !b.clearJoin(ctx, k) || !b.verifyJoin(k) {
		return
	}
	member, err := b.lookupMember(ctx, k.group, k.uid)
	if err != nil || (member.Status != "member" && !(member.Status == "restricted" && member.IsMember)) {
		return
	}
	// Without only_if_banned, Telegram removes a current supergroup member and allows re-entry.
	method := "unbanChatMember"
	if b.known[k.group].Type == "group" {
		method = "banChatMember"
	}
	err = b.api.call(ctx, method, map[string]any{"chat_id": k.group, "user_id": k.uid}, nil)
	log.Printf("chat=%d user=%d verification=%s removed=%t err=%v", k.group, k.uid, reason, err == nil, err)
	b.record(k.group, event{At: time.Now().Unix(), User: k.uid, Reason: reason, Action: "kick", Success: err == nil})
}

func (b *bot) pollSeconds(now time.Time) int {
	seconds := 45
	for _, q := range b.joins {
		seconds = min(seconds, max(0, int(math.Ceil(q.deadline.Sub(now).Seconds()))))
	}
	return seconds
}

func (b *bot) expireJoins(ctx context.Context, now time.Time) {
	for k, q := range b.joins {
		if !now.Before(q.deadline) {
			b.failJoin(ctx, k, "验证超时")
		}
	}
}
