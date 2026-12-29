package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

var china = time.FixedZone("UTC+8", 8*3600)
var actionName = map[string]string{"ban": "删帖并封禁", "mute": "删帖并禁言", "delete": "仅删帖", "unban": "解除封禁", "kick": "移出群组"}
var listName = map[string]string{"words": "关键词", "regex": "正则规则", "white": "白名单", "black": "黑名单"}

func label(on bool) string {
	if on {
		return "🟢 已开启"
	}
	return "⚪ 已关闭"
}

func short(text string, n int) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

func today() int64 {
	now := time.Now().In(china)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, china).Unix()
}

func pageRange(kind, offset string, count int) (int, int, row) {
	start, _ := strconv.Atoi(offset)
	if start < 0 || start >= count {
		start = 0
	}
	end := min(start+8, count)
	var nav row
	if start > 0 {
		nav = append(nav, button{"‹ 上一页", kind + ":" + strconv.Itoa(start-8)})
	}
	if end < count {
		nav = append(nav, button{"下一页 ›", kind + ":" + strconv.Itoa(end)})
	}
	return start, end, nav
}

func (b *bot) show(ctx context.Context, uid int64, s *panel, page, note string) {
	kind, arg, _ := strings.Cut(page, ":")
	var rows []row
	var text, input string
	back := row{{"‹ 管理首页", "home"}, {"关闭", "close"}}
	if kind == "groups" && b.config.owners[uid] {
		var ids []int64
		for id := range b.known {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		start, end, nav := pageRange(kind, arg, len(ids))
		for _, id := range ids[start:end] {
			rows = append(rows, row{{fmt.Sprintf("%s · %d", short(b.known[id].Title, 22), id), fmt.Sprintf("group:%d", id)}})
		}
		if len(nav) > 0 {
			rows = append(rows, nav)
		}
		rows = append(rows, row{{"关闭", "close"}})
		b.render(ctx, uid, s, fmt.Sprintf("选择要管理的群组（%d）\n机器人入群或收到群消息后，群组会出现在这里。", len(ids)), "", rows)
		return
	}
	g := s.group
	p, ok := b.policy(g)
	if !ok {
		b.notice(ctx, uid, "无法读取群配置，本次操作已取消。")
		return
	}
	title := fmt.Sprintf("%s · %d", short(b.known[g].Title, 45), g)
	mode := "正式拦截"
	if p.DryRun {
		mode = "试运行 · 不执行处罚"
	}
	switch kind {
	case "home":
		stats, err := b.db.stats(g, today())
		counts := fmt.Sprintf("今日命中 %d 条 · 删除 %d 条 · 封禁 %d 次", stats.Hits, stats.Deleted, stats.Banned)
		if err != nil {
			counts = "今日统计暂不可用"
		}
		text = fmt.Sprintf("🛡 群组管理\n%s\n\n防护：%s\n模式：%s\n自动处罚：%s\n举报：%s · %d 票\n\n%s", title, label(!p.Disabled), mode, actionName[p.Action], label(!p.ReportsOff), p.Threshold, counts)
		rows = []row{
			{{"🧮 进群验证 · " + label(!p.JoinOff && !p.Disabled && !p.DryRun), "join"}},
			{{"防护开关", "guard"}, {"⚙️ 处罚设置", "action"}},
			{{"📝 关键词", "words"}, {"🔍 正则规则", "regex"}},
			{{"👥 白名单", "white"}, {"🚫 黑名单", "black"}},
			{{"🗳 举报设置", "reports"}, {"🌐 多语言规则", "builtin"}},
			{{"📊 拦截统计", "stats"}, {"📋 处罚记录", "recent"}},
			{{"🔓 解除封禁", "add:unban"}, {"🔐 权限检测", "permissions"}},
		}
		if b.config.owners[uid] {
			rows = append(rows, row{{"切换群组", "groups"}})
		}
		back = row{{"刷新", "home"}, {"关闭菜单", "close"}}
	case "join":
		text = "🧮 进群验证：" + label(!p.JoinOff) + "\n\n新成员须在 60 秒内本人点选随机算术题的正确答案。答错一次或超时将移出群组，允许重新加入。管理员、机器人和白名单用户免验。\n\n关闭验证会取消本群正在进行的题目。"
		if p.Disabled || p.DryRun {
			text += "\n当前防护已暂停或处于试运行，验证暂不执行。"
		}
		rows = append(rows, row{{"开启验证", "set:join:on"}, {"关闭验证", "set:join:off"}})
	case "guard":
		text = "防护：" + label(!p.Disabled) + "\n当前模式：" + mode + "\n\n关闭防护会暂停自动拦截和举报。切换到试运行后只记录命中，不再处罚。两者都会取消进行中的举报。"
		rows = append(rows, row{{"开启防护", "set:guard:on"}, {"暂停防护", "set:guard:off"}})
		if b.config.dryRun {
			text += "\n服务器已锁定试运行模式。"
		} else {
			rows = append(rows, row{{"试运行", "set:mode:test"}, {"正式拦截", "set:mode:live"}})
		}
	case "action":
		text = "自动处罚：" + actionName[p.Action] + "\n\n封禁和禁言不自动解除。超级群封禁会连同该成员的其他消息一起删除。这里不改变举报投票的处罚。"
		rows = append(rows, row{{"仅删除消息", "set:action:delete"}})
		if b.known[g].Type == "supergroup" {
			rows = append(rows, row{{"删除并禁言", "set:action:mute"}})
		}
		rows = append(rows, row{{"删除并永久封禁", "set:action:ban"}})
	case "reports":
		text = fmt.Sprintf("成员举报：%s\n10 分钟内满 %d 票执行。新门槛只影响新投票，关闭后已有投票不再执行。\n超级群删帖并禁言，普通群删帖并移出。", label(!p.ReportsOff), p.Threshold)
		rows = append(rows, row{{"开启举报", "set:reports:on"}, {"关闭举报", "set:reports:off"}})
		var votes row
		for n := 2; n <= 10; n++ {
			votes = append(votes, button{fmt.Sprintf("%d 票", n), fmt.Sprintf("set:votes:%d", n)})
			if len(votes) == 3 {
				rows = append(rows, votes)
				votes = nil
			}
		}
	case "builtin":
		text = "内置多语言规则：" + label(!p.BuiltinOff) + "\n\n检测中文及其他语言的引流、博彩、刷单等广告。关闭后，关键词、正则、黑名单和举报仍独立生效。"
		if !b.config.rules.builtin {
			text += "\n服务器已禁用内置规则。"
		} else {
			rows = append(rows, row{{"开启规则", "set:builtin:on"}, {"关闭规则", "set:builtin:off"}})
		}
	case "words", "regex", "white", "black":
		items := entries(p.settings, kind)
		text = fmt.Sprintf("本群%s · %d 项\n", listName[kind], len(items))
		switch kind {
		case "white":
			text += "自动拦截和举报均豁免。"
		case "black":
			text += "下次发言时按本群策略处理，不影响管理员和白名单。移除规则不会自动解封。"
		default:
			text += "命中任一规则即处理，请避免范围过宽。"
		}
		text += "\n下方只列本群新增项，点击 × 可移除。"
		start, end, nav := pageRange(kind, arg, len(items))
		for _, item := range items[start:end] {
			rows = append(rows, row{{"×  " + short(item, 40), "remove:" + kind + ":" + item}})
		}
		if len(nav) > 0 {
			rows = append(rows, nav)
		}
		rows = append(rows, row{{"＋ 添加" + listName[kind], "add:" + kind}})
	case "add":
		input = arg
		text = map[string]string{"words": "发送一个关键词（最多 64 个字符）。", "regex": "发送一条 Go 正则表达式（最多 256 个字符，不允许匹配空串）。", "white": "发送要豁免的用户数字 ID。", "black": "发送要加入黑名单的用户数字 ID。", "unban": "发送要解除封禁的用户数字 ID。下一步会让你确认。"}[arg] + "\n请输入一条私聊消息，或发送 /cancel 取消。"
	case "confirm":
		text = "确认解除用户 " + arg + " 的封禁？\n这不会主动拉人进群，也不会恢复已删除的消息。如在本群黑名单中，请先移除。"
		rows = append(rows, row{{"确认解除封禁", "free:" + arg}})
	case "permissions":
		var m chatMember
		err := b.api.call(ctx, "getChatMember", map[string]any{"chat_id": g, "user_id": b.self}, &m)
		if err != nil || m.User.ID != b.self {
			text = "无法获取机器人权限。请确认机器人仍在群里。"
		} else {
			text = fmt.Sprintf("机器人 @%s\n管理员：%s\n删除消息：%s\n限制成员：%s\n\n举报投票还需要在群内发送投票的权限。", b.username, label(m.Status == "administrator"), label(m.CanDelete), label(m.CanRestrict))
		}
	case "stats":
		day, err1 := b.db.stats(g, today())
		all, err2 := b.db.stats(g, 0)
		if err1 != nil || err2 != nil {
			text = "读取统计失败。"
			break
		}
		text = fmt.Sprintf("📊 拦截统计　今日 / 累计\n\n命中：%d / %d\n删除：%d / %d\n封禁：%d / %d\n禁言：%d / %d\n\n今日按北京时间计算。含通过的举报，不含试运行。", day.Hits, all.Hits, day.Deleted, all.Deleted, day.Banned, all.Banned, day.Muted, all.Muted)
	case "recent":
		events, err := b.db.recent(g)
		text = "📋 最近 10 次处置 · 北京时间"
		if err != nil {
			text = "读取记录失败。"
		} else if len(events) == 0 {
			text += "\n暂无处置记录。"
		}
		for _, e := range events {
			status := "成功"
			if !e.Success {
				status = "失败"
			}
			if e.Action != "unban" && e.Action != "kick" && !e.Deleted {
				status += " · 未删除"
			}
			text += fmt.Sprintf("\n\n%s · 用户 %d\n%s / %s · %s", time.Unix(e.At, 0).In(china).Format("01-02 15:04"), e.User, e.Reason, actionName[e.Action], status)
		}
	default:
		return
	}
	if kind != "home" {
		text = title + "\n\n" + text
	}
	if note != "" {
		text = note + "\n\n" + text
	}
	b.render(ctx, uid, s, text, input, append(rows, back))
}

func entries(cfg settings, kind string) []string {
	if kind == "words" {
		return cfg.Keywords
	}
	if kind == "regex" {
		return cfg.Patterns
	}
	ids := cfg.White
	if kind == "black" {
		ids = cfg.Black
	}
	var items []string
	for _, id := range ids {
		items = append(items, strconv.FormatInt(id, 10))
	}
	return items
}

func (b *bot) change(ctx context.Context, uid int64, s *panel, kind, rest string) {
	key, value, _ := strings.Cut(rest, ":")
	page := key
	cfg, err := b.db.load(s.group)
	if err != nil {
		b.notice(ctx, uid, "读取配置失败，未修改。")
		return
	}
	if kind == "remove" {
		id, _ := strconv.ParseInt(value, 10, 64)
		switch key {
		case "words":
			cfg.Keywords = slices.DeleteFunc(cfg.Keywords, func(v string) bool { return v == value })
		case "regex":
			cfg.Patterns = slices.DeleteFunc(cfg.Patterns, func(v string) bool { return v == value })
		case "white":
			cfg.White = slices.DeleteFunc(cfg.White, func(v int64) bool { return v == id })
		case "black":
			cfg.Black = slices.DeleteFunc(cfg.Black, func(v int64) bool { return v == id })
		}
	} else {
		switch key {
		case "guard":
			cfg.Disabled = value == "off"
		case "join":
			cfg.JoinOff = value == "off"
		case "mode":
			cfg.DryRun = value == "test"
			page = "guard"
		case "action":
			cfg.Action = value
		case "reports":
			cfg.ReportsOff = value == "off"
		case "votes":
			cfg.Threshold, _ = strconv.Atoi(value)
			page = "reports"
		case "builtin":
			cfg.BuiltinOff = value == "off"
		default:
			return
		}
	}
	b.persist(ctx, uid, s, page, cfg)
}

func (b *bot) persist(ctx context.Context, uid int64, s *panel, page string, cfg settings) {
	if err := b.saveSettings(s.group, cfg); err != nil {
		log.Printf("save settings: %v", err)
		b.notice(ctx, uid, "保存失败，未修改设置。")
		return
	}
	b.cancelJoins(ctx, s.group, false)
	b.show(ctx, uid, s, page, "✅ 已保存，立即生效。")
}

func parseUser(value string) (int64, bool) {
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0 && id < 1<<52 && strconv.FormatInt(id, 10) == value
}

func (b *bot) submit(ctx context.Context, uid int64, s *panel, text string) {
	key := s.input
	value := strings.TrimSpace(text)
	reject := func(msg string) { b.notice(ctx, uid, msg+" 请重新输入，或发送 /cancel。") }
	if value == "" || strings.ContainsAny(value, "\r\n") {
		reject("请一次发送一项。")
		return
	}
	cfg, err := b.db.load(s.group)
	if err != nil {
		reject("无法读取配置。")
		return
	}
	items := entries(cfg, key)
	if key != "unban" && (len(items) >= 100 || slices.Contains(items, value)) {
		reject("该项已存在或已达 100 项上限。")
		return
	}
	switch key {
	case "words":
		if len([]rune(value)) > 64 || normalizeKeyword(value) == "" || slices.ContainsFunc(cfg.Keywords, func(v string) bool { return normalizeKeyword(v) == normalizeKeyword(value) }) {
			reject("关键词为空、重复或过长。")
			return
		}
		cfg.Keywords = append(cfg.Keywords, value)
	case "regex":
		if len([]rune(value)) > 256 {
			reject("正则过长。")
			return
		}
		if _, err := newRules(true, nil, []string{value}); err != nil {
			reject("表达式无效或可以匹配空字符串。")
			return
		}
		cfg.Patterns = append(cfg.Patterns, value)
	case "white", "black", "unban":
		id, ok := parseUser(value)
		if !ok {
			reject("请输入正整数用户 ID，不是用户名或群号。")
			return
		}
		if key == "unban" {
			if slices.Contains(cfg.Black, id) {
				reject("该用户仍在本群黑名单中，请先移除。")
				return
			}
			b.show(ctx, uid, &panel{group: s.group}, "confirm:"+value, "")
			return
		}
		if slices.Contains(cfg.White, id) || slices.Contains(cfg.Black, id) || b.config.exempt[id] {
			reject("此 ID 已在名单中，请先移除。")
			return
		}
		if key == "white" {
			cfg.White = append(cfg.White, id)
		} else {
			cfg.Black = append(cfg.Black, id)
		}
	default:
		return
	}
	b.persist(ctx, uid, &panel{group: s.group}, key, cfg)
}

func (b *bot) unban(ctx context.Context, uid int64, s *panel, value string) {
	id, ok := parseUser(value)
	p, loaded := b.policy(s.group)
	if !ok || !loaded || p.blocked(id) || p.DryRun {
		b.show(ctx, uid, s, "home", "未解封：请检查黑名单和试运行状态。")
		return
	}
	m, err := b.lookupMember(ctx, s.group, id)
	if err != nil || m.Status != "kicked" {
		b.show(ctx, uid, s, "home", "没有查到该用户的封禁状态，未执行操作。")
		return
	}
	err = b.api.call(ctx, "unbanChatMember", map[string]any{"chat_id": s.group, "user_id": id, "only_if_banned": true}, nil)
	b.record(s.group, event{At: time.Now().Unix(), User: id, Reason: "manual", Action: "unban", Success: err == nil})
	msg := "已解除该用户的封禁。"
	if err != nil {
		msg = "解除封禁失败，请检查机器人权限。"
	}
	b.show(ctx, uid, s, "home", msg)
}
