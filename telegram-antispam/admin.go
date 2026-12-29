package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

type adminState struct {
	db       *store
	self     int64
	known    map[int64]chat
	policies map[int64]*groupPolicy
	panels   map[int64]*panel
}

type callbackQuery struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

type panel struct {
	group, message int64
	until          time.Time
	actions        map[string]string
	input          string
}

func (b *bot) initAdmin(ctx context.Context) error {
	var me struct {
		ID       int64
		Username string
	}
	if err := b.api.call(ctx, "getMe", map[string]any{}, &me); err != nil {
		return err
	}
	b.self, b.username = me.ID, me.Username
	path := os.Getenv("DB_PATH")
	if path == "" {
		path = "telegram-antispam.db"
	}
	db, err := openStore(path)
	if err != nil {
		return err
	}
	groups, err := db.groups()
	if err != nil {
		db.close()
		return err
	}
	b.db = db
	b.known = make(map[int64]chat)
	for _, g := range groups {
		if g.isGroup() && b.allowed(g.ID) {
			b.known[g.ID] = g
		}
	}
	type cmd struct {
		Name string `json:"command"`
		Desc string `json:"description"`
	}
	help := cmd{"help", "查看使用说明"}
	report := cmd{"report", "回复可疑消息发起举报"}
	admin := cmd{"admin", "打开群管理面板"}
	stats := cmd{"stats", "查看本群拦截统计"}
	for scope, commands := range map[string][]cmd{
		"all_group_chats":         {report, help},
		"all_chat_administrators": {admin, stats, report, help},
		"all_private_chats":       {{"start", "使用说明和我的 ID"}, admin, stats, help},
	} {
		args := map[string]any{"scope": map[string]string{"type": scope}, "commands": commands}
		if err := b.api.call(ctx, "setMyCommands", args, nil); err != nil {
			log.Printf("commands %s: %v", scope, err)
		}
	}
	if err := b.api.call(ctx, "setChatMenuButton", map[string]any{"menu_button": map[string]string{"type": "commands"}}, nil); err != nil {
		log.Printf("menu: %v", err)
	}
	return nil
}

func (b *bot) access(ctx context.Context, group, uid int64) (read, write bool) {
	if uid <= 0 || !b.allowed(group) || !b.known[group].isGroup() {
		return false, false
	}
	if b.config.owners[uid] {
		return true, true
	}
	m, err := b.lookupMember(ctx, group, uid)
	if err != nil {
		return false, false
	}
	switch m.Status {
	case "creator":
		return true, true
	case "administrator":
		return true, m.CanRestrict && (m.CanDelete || b.known[group].Type == "group")
	}
	return false, false
}

func (b *bot) notice(ctx context.Context, id int64, text string) {
	var sent message
	if err := b.api.call(ctx, "sendMessage", map[string]any{"chat_id": id, "text": text}, &sent); err != nil {
		log.Printf("notice: %v", err)
	}
}

const instructions = "🛡 群组反垃圾助手\n\n回复可疑消息，发送 /report 或「举报」发起投票。\n群主和管理员在目标群发送 /admin 打开私聊面板，或发送 /stats 查看统计。\n请授予机器人删除消息、限制成员权限。"

func (b *bot) command(ctx context.Context, m *message) bool {
	if b.db == nil || m.ForwardOrigin != nil || m.From.IsBot || m.SenderChat != nil || m.From.ID <= 0 {
		return false
	}
	uid := m.From.ID
	if m.Chat.isGroup() && !strings.HasPrefix(strings.TrimSpace(m.Text), "/") {
		return false
	}
	cmd := b.addressed(ctx, m.Text)
	parts := strings.Fields(m.Text)
	if m.Chat.isGroup() {
		if len(parts) != 1 || !b.allowed(m.Chat.ID) {
			return false
		}
		switch cmd {
		case "/help", "/start":
			b.notice(ctx, m.Chat.ID, instructions)
			return true
		case "/admin", "/stats":
			if ok, _ := b.access(ctx, m.Chat.ID, uid); !ok {
				return false
			}
			link := fmt.Sprintf("https://t.me/%s?start=%s_%d", b.username, cmd[1:], -m.Chat.ID)
			args := map[string]any{"chat_id": m.Chat.ID, "text": "管理操作在私聊中进行，仅本群管理员可访问。", "reply_markup": map[string]any{"inline_keyboard": [][]map[string]string{{{"text": "🛡 打开管理面板", "url": link}}}}}
			if m.IsTopic && m.ThreadID > 0 {
				args["message_thread_id"] = m.ThreadID
			}
			var sent message
			if err := b.api.call(ctx, "sendMessage", args, &sent); err != nil {
				log.Printf("admin link: %v", err)
			}
			return true
		}
		return false
	}
	if m.Chat.Type != "private" || m.Chat.ID != uid {
		return false
	}
	s := b.panels[uid]
	if s != nil && !time.Now().Before(s.until) {
		delete(b.panels, uid)
		s = nil
	}
	var group int64
	page := "home"
	switch {
	case cmd == "/start" && len(parts) == 2:
		delete(b.panels, uid)
		kind, id, _ := strings.Cut(parts[1], "_")
		n, err := strconv.ParseInt(id, 10, 64)
		if (kind != "admin" && kind != "stats") || err != nil || n <= 0 {
			b.notice(ctx, uid, instructions)
			return true
		}
		group = -n
		if kind == "stats" {
			page = "stats"
		}
	case cmd == "/start" || cmd == "/help":
		if s != nil {
			s.input = ""
		}
		b.notice(ctx, uid, fmt.Sprintf("%s\n\n你的 Telegram ID：%d", instructions, uid))
		return true
	case cmd == "/admin" || cmd == "/stats":
		if b.config.owners[uid] && (cmd == "/admin" || s == nil || s.group == 0) {
			b.show(ctx, uid, &panel{}, "groups", "")
			return true
		}
		if s == nil || s.group == 0 {
			b.notice(ctx, uid, "请先在要管理的群里发送 "+cmd+"，点击按钮进入私聊。")
			return true
		}
		group = s.group
		if cmd == "/stats" {
			page = "stats"
		}
	case cmd == "/cancel" && s != nil && s.group != 0:
		group = s.group
	case s != nil && s.input != "" && m.Text != "" && !strings.HasPrefix(m.Text, "/"):
		if _, write := b.access(ctx, s.group, uid); !write {
			delete(b.panels, uid)
			b.notice(ctx, uid, "权限不足，操作已取消。")
			return true
		}
		b.submit(ctx, uid, s, m.Text)
		return true
	default:
		return false
	}
	if ok, _ := b.access(ctx, group, uid); !ok {
		b.notice(ctx, uid, "无法确认本群管理员身份，请检查权限或从群内重新进入。")
		return true
	}
	b.show(ctx, uid, &panel{group: group}, page, "")
	return true
}

func (b *bot) callback(ctx context.Context, q *callbackQuery) {
	uid := q.From.ID
	s, m := b.panels[uid], q.Message
	answer := func(text string) {
		args := map[string]any{"callback_query_id": q.ID, "text": text, "show_alert": text != ""}
		if err := b.api.call(ctx, "answerCallbackQuery", args, nil); err != nil {
			log.Printf("callback: %v", err)
		}
	}
	if q.From.IsBot || s == nil || m == nil || m.Chat.Type != "private" || m.Chat.ID != uid || m.ID != s.message || !time.Now().Before(s.until) || s.actions[q.Data] == "" {
		answer("按钮已失效，请从群内重新发送 /admin。")
		return
	}
	action := s.actions[q.Data]
	if action == "close" {
		answer("")
		delete(b.panels, uid)
		var edited message
		if err := b.api.call(ctx, "editMessageText", map[string]any{"chat_id": uid, "message_id": m.ID, "text": "管理面板已关闭。", "reply_markup": map[string]any{"inline_keyboard": [][]any{}}}, &edited); err != nil {
			log.Printf("close: %v", err)
		}
		return
	}
	if strings.HasPrefix(action, "groups") && b.config.owners[uid] {
		answer("")
		b.show(ctx, uid, &panel{message: m.ID}, action, "")
		return
	}
	if id, ok := strings.CutPrefix(action, "group:"); ok && b.config.owners[uid] {
		n, _ := strconv.ParseInt(id, 10, 64)
		s = &panel{group: n, message: m.ID}
		action = "home"
	}
	read, write := b.access(ctx, s.group, uid)
	if !read {
		delete(b.panels, uid)
		answer("无法确认管理员身份，未执行操作。")
		return
	}
	kind, rest, _ := strings.Cut(action, ":")
	switch kind {
	case "set", "add", "remove", "free", "confirm":
		if !write {
			answer("修改设置需要群主或同时具备删除消息和限制成员权限的管理员。")
			return
		}
	}
	answer("")
	switch kind {
	case "set", "remove":
		b.change(ctx, uid, s, kind, rest)
	case "free":
		b.unban(ctx, uid, s, rest)
	default:
		b.show(ctx, uid, s, action, "")
	}
}

type button struct{ label, action string }
type row []button

func (b *bot) render(ctx context.Context, uid int64, s *panel, text, input string, rows []row) {
	next := &panel{group: s.group, input: input, until: time.Now().Add(15 * time.Minute), actions: map[string]string{}}
	var keyboard [][]map[string]string
	for _, line := range rows {
		var keys []map[string]string
		for _, k := range line {
			key := rand.Text()
			next.actions[key] = k.action
			keys = append(keys, map[string]string{"text": k.label, "callback_data": key})
		}
		keyboard = append(keyboard, keys)
	}
	args := map[string]any{"chat_id": uid, "text": text, "reply_markup": map[string]any{"inline_keyboard": keyboard}, "link_preview_options": map[string]bool{"is_disabled": true}}
	method := "sendMessage"
	if s.message != 0 {
		method = "editMessageText"
		args["message_id"] = s.message
	} else {
		args["protect_content"] = true
	}
	var sent message
	if err := b.api.call(ctx, method, args, &sent); err != nil {
		log.Printf("panel: %v", err)
		delete(b.panels, uid)
		if s.message != 0 {
			b.notice(ctx, uid, "面板未能刷新，请回到群里发送 /admin 查看最新状态。")
		}
		return
	}
	next.message = sent.ID
	if b.panels == nil {
		b.panels = make(map[int64]*panel)
	}
	for id, old := range b.panels {
		if time.Now().After(old.until) {
			delete(b.panels, id)
		}
	}
	b.panels[uid] = next
}
