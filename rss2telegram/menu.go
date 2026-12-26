package main

import (
	"crypto/sha256"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

type button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type reply struct {
	text     string
	keyboard [][]button
}

func (api telegram) registerCommands() {
	args := map[string]any{
		"scope": map[string]string{"type": "all_private_chats"},
		"commands": []map[string]string{
			{"command": "menu", "description": "打开订阅菜单"},
			{"command": "add", "description": "添加网站或 RSS / Atom 订阅"},
			{"command": "list", "description": "查看我的订阅和读取状态"},
			{"command": "remove", "description": "取消订阅"},
			{"command": "help", "description": "查看使用帮助"},
			{"command": "start", "description": "开始使用"},
		},
	}
	for {
		r := api.call("setMyCommands", args)
		if r.OK {
			return
		}
		log.Printf("Telegram setMyCommands failed (code %d)", r.Code)
		if r.Code >= 400 && r.Code < 500 && r.Code != 429 {
			return
		}
		time.Sleep(time.Duration(max(60, r.Parameters.Retry)) * time.Second)
	}
}

const help = `直接发送网站地址或 RSS / Atom 链接即可订阅（支持自动识别订阅地址）。首次读取时跳过历史文章，之后有新文章会通知你。

在「我的订阅」中可查看读取状态和翻页；如需取消订阅，请进入「退订管理」。也可以使用以下命令。

/menu 打开主菜单
/add https://example.org 自动识别并添加订阅
/list 查看订阅，/list 2 查看第 2 页
/remove 打开退订菜单
/remove 3 直接退订 #3`

var (
	addButton    = button{"➕ 添加订阅", "add"}
	listButton   = button{"📋 我的订阅", "list:1"}
	removeButton = button{"🗑️ 退订管理", "remove:1"}
	homeButton   = button{"↩️ 主菜单", "menu"}
)

func menu(text string) reply {
	return reply{text, [][]button{{addButton, listButton}, {removeButton, {"❓ 使用帮助", "help"}}}}
}

func parseCommand(text string) (string, string) {
	p := strings.Fields(text)
	if len(p) == 0 {
		return "", ""
	}
	if strings.HasPrefix(p[0], "/") {
		if len(p) > 2 {
			return "", ""
		}
		cmd, _, _ := strings.Cut(strings.ToLower(p[0]), "@")
		arg := ""
		if len(p) == 2 {
			arg = p[1]
		}
		return cmd, arg
	}
	if len(p) == 1 {
		low := strings.ToLower(p[0])
		if strings.HasPrefix(low, "http") || inputURL(p[0]) != "" {
			return "/add", p[0]
		}
		return "", ""
	}
	var found string
	for _, tok := range p {
		low := strings.ToLower(strings.TrimPrefix(tok, "<"))
		if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
			continue
		}
		if u := inputURL(tok); u != "" {
			if found != "" && found != u {
				return "", ""
			}
			found = u
		}
	}
	if found != "" {
		return "/add", found
	}
	return "", ""
}

func (b *bot) addRequest(u update) (int64, string, bool) {
	if u.Callback != nil {
		return 0, "", false
	}
	m := u.Message
	if m.Chat.Type != "private" || m.Chat.ID <= 0 || !b.canUse(m.Chat.ID) || m.Text == "" {
		return 0, "", false
	}
	cmd, arg := parseCommand(m.Text)
	if cmd != "/add" || arg == "" {
		return 0, "", false
	}
	raw := inputURL(arg)
	if raw == "" {
		return 0, "", false
	}
	existing, errMsg := b.checkAdd(m.Chat.ID, raw)
	if errMsg != "" || (existing != nil && existing.Ready) {
		return 0, "", false
	}
	return m.Chat.ID, raw, true
}

func (b *bot) command(chat int64, text string) reply {
	cmd, arg := parseCommand(text)
	switch cmd {
	case "/start", "/menu":
		return menu("RSS 订阅助手\n\n直接发送网站地址或 RSS / Atom 链接即可订阅（支持自动识别订阅地址）。有新文章时，我会在这里通知你。")
	case "/help":
		return helpMenu()
	case "/add":
		if arg == "" {
			return reply{"请发送网站地址或 RSS / Atom 订阅链接，例如 https://example.org 或 https://example.org/feed.xml\n\n支持自动识别订阅地址，首次读取会跳过历史文章。", [][]button{{listButton, homeButton}}}
		}
		return menu(b.add(chat, arg))
	case "/remove":
		if arg == "" {
			return b.removeMenu(chat, 1, false)
		}
		id, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
		if err != nil || id < 1 {
			return menu("用法：/remove 编号（可用 /list 查看）")
		}
		return menu(b.remove(chat, id))
	case "/list":
		page := 1
		if arg != "" {
			page, _ = strconv.Atoi(arg)
		}
		return b.list(chat, page, false)
	}
	return helpMenu()
}

func helpMenu() reply {
	return reply{help, [][]button{{addButton, listButton}, {removeButton, homeButton}}}
}

// IDs can be reused after a restart. Bind both buttons to the user and URL
// without putting a potentially private feed address in callback_data.
func (f *feed) buttonKey(chat int64) string {
	hash := sha256.Sum256(fmt.Appendf(nil, "%d:%s", chat, f.URL))
	return fmt.Sprintf("%d:%x", f.ID, hash[:8])
}

func (b *bot) list(chat int64, page int, fromButton bool) reply {
	return b.renderPage(chat, page, fromButton, false)
}

func (b *bot) removeMenu(chat int64, page int, fromButton bool) reply {
	return b.renderPage(chat, page, fromButton, true)
}

func (b *bot) renderPage(chat int64, page int, fromButton, allowRemove bool) reply {
	var ids []int
	for id, f := range b.feeds {
		if _, ok := f.Users[chat]; ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		if allowRemove {
			return reply{"还没有可退订的订阅。", [][]button{{addButton, homeButton}}}
		}
		return reply{"还没有订阅。直接发送网站地址或 RSS / Atom 链接即可添加。", [][]button{{addButton, homeButton}}}
	}
	slices.Sort(ids)
	const size = 5
	pages := (len(ids) + size - 1) / size
	if fromButton {
		page = min(page, pages) // The last page may have disappeared after unsubscribing.
	}
	if page < 1 || page > pages {
		return menu(fmt.Sprintf("用法：/list 页码（1 至 %d）", pages))
	}
	var out strings.Builder
	if allowRemove {
		fmt.Fprintf(&out, "退订管理（%d/%d）\n点击下方按钮选择要退订的订阅：", page, pages)
	} else {
		fmt.Fprintf(&out, "我的订阅（%d/%d）", page, pages)
	}
	var buttons []button
	for _, id := range ids[(page-1)*size : min(page*size, len(ids))] {
		f := b.feeds[id]
		status := "检查中"
		if f.Failed {
			status = "读取失败，将重试"
		} else if f.Ready {
			status = "监控中"
		}
		fmt.Fprintf(&out, "\n\n#%d [%s] %s\n%s", id, status, f.Title, clean(f.URL, 180))
		if allowRemove {
			buttons = append(buttons, button{fmt.Sprintf("退订 #%d", id), fmt.Sprintf("ask:%d:%s", page, f.buttonKey(chat))})
		}
	}
	var rows [][]button
	if len(buttons) > 0 {
		rows = slices.Collect(slices.Chunk(buttons, 2))
	}
	navPrefix := "list"
	if allowRemove {
		navPrefix = "remove"
	}
	var nav []button
	if page > 1 {
		nav = append(nav, button{"◀ 上一页", fmt.Sprintf("%s:%d", navPrefix, page-1)})
	}
	if page < pages {
		nav = append(nav, button{"下一页 ▶", fmt.Sprintf("%s:%d", navPrefix, page+1)})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	if allowRemove {
		return reply{out.String(), append(rows, []button{listButton, homeButton})}
	}
	return reply{out.String(), append(rows, []button{addButton, homeButton})}
}

func (b *bot) callback(chat int64, data string) reply {
	switch data {
	case "menu", "add", "help":
		return b.command(chat, "/"+data)
	}
	action, args, _ := strings.Cut(data, ":")
	pageText, key, hasKey := strings.Cut(args, ":")
	page, err := strconv.Atoi(pageText)
	if err != nil || page < 1 || pageText != strconv.Itoa(page) {
		return reply{}
	}
	switch action {
	case "list":
		if hasKey {
			return reply{}
		}
		return b.list(chat, page, true)
	case "remove":
		if hasKey {
			return reply{}
		}
		return b.removeMenu(chat, page, true)
	case "ask", "confirm":
		idText, _, _ := strings.Cut(key, ":")
		id, _ := strconv.Atoi(idText)
		f := b.feeds[id]
		stale := "该订阅已失效，请重新打开「退订管理」。"
		if f == nil {
			return menu(stale)
		}
		if _, ok := f.Users[chat]; !ok || key != f.buttonKey(chat) {
			return menu(stale)
		}
		if action == "confirm" {
			result := b.remove(chat, id)
			rm := b.removeMenu(chat, page, true)
			rm.text = result + "\n\n" + rm.text
			return rm
		}
		text := fmt.Sprintf("确认退订 #%d 吗？\n%s\n%s", id, f.Title, clean(f.URL, 180))
		return reply{text, [][]button{{
			{"返回退订", fmt.Sprintf("remove:%d", page)},
			{"确认退订", "confirm:" + args},
		}}}
	}
	return reply{}
}
