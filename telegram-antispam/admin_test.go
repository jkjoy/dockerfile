package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"time"
)

type adminFixture struct {
	bot
	t                 *testing.T
	role              string
	limited           bool
	last, alert, link string
	scopes            map[string]string
	unbans, sent      int
}

func adminBot(t *testing.T) *adminFixture {
	t.Helper()
	f := &adminFixture{t: t, role: "administrator", scopes: make(map[string]string)}
	f.config.rules = &rules{builtin: true}
	f.api = newTelegram("123:test")
	f.api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var a struct {
			User         int64 `json:"user_id"`
			Chat         int64 `json:"chat_id"`
			Message      int64 `json:"message_id"`
			Text         string
			Scope        struct{ Type string }
			Commands     []struct{ Command string }
			OnlyIfBanned bool `json:"only_if_banned"`
			Markup       struct {
				Rows [][]struct {
					URL  string
					Data string `json:"callback_data"`
				} `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		if err := json.NewDecoder(req.Body).Decode(&a); err != nil {
			t.Fatal(err)
		}
		result := "true"
		switch method := path.Base(req.URL.Path); method {
		case "getMe":
			result = `{"id":123,"is_bot":true,"username":"GuardBot"}`
		case "setMyCommands":
			for _, c := range a.Commands {
				f.scopes[a.Scope.Type] += "/" + c.Command
			}
		case "setChatMenuButton":
		case "getChatMember":
			role := f.role
			if a.User == 88 {
				role = "kicked"
			}
			if a.User == 123 {
				role = "administrator"
			}
			if a.Chat != -1001 {
				role = "member"
			}
			result = fmt.Sprintf(`{"user":{"id":%d,"is_bot":%t},"status":%q,"can_delete_messages":true,"can_restrict_members":%t}`, a.User, a.User == 123, role, !f.limited)
		case "sendMessage", "editMessageText":
			f.last = a.Text
			if method == "sendMessage" {
				f.sent++
				a.Message = int64(f.sent)
			}
			for _, row := range a.Markup.Rows {
				for _, key := range row {
					if a.Chat < 0 {
						if key.Data != "" || key.URL == "" {
							t.Fatal("private menu leaked into group")
						}
						f.link = key.URL
					} else if len(key.Data) < 1 || len(key.Data) > 64 {
						t.Fatalf("bad callback data %q", key.Data)
					}
				}
			}
			result = fmt.Sprintf(`{"message_id":%d}`, a.Message)
		case "answerCallbackQuery":
			f.alert = a.Text
		case "unbanChatMember":
			if !a.OnlyIfBanned || a.Chat != -1001 || a.User != 88 {
				t.Fatal("unsafe unban")
			}
			f.unbans++
		default:
			t.Fatalf("unexpected API call: %s", method)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + `}`))}, nil
	})
	t.Setenv("DB_PATH", ":memory:")
	if err := f.initAdmin(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.db.close() })
	return f
}

func (f *adminFixture) send(id int64, text string) {
	c := chat{ID: id, Type: "private"}
	if id < 0 {
		c.Type = "supergroup"
		c.Title = "测试群"
	}
	f.handle(f.t.Context(), update{Message: &message{ID: 10, Chat: c, From: user{ID: 7}, Text: text}})
}

func (f *adminFixture) query(action string) *callbackQuery {
	f.t.Helper()
	s := f.panels[7]
	if s == nil {
		f.t.Fatalf("no panel for %q: %s", action, f.last)
	}
	for key, a := range s.actions {
		if a == action {
			return &callbackQuery{ID: "test", From: user{ID: 7}, Message: &message{ID: s.message, Chat: chat{ID: 7, Type: "private"}}, Data: key}
		}
	}
	f.t.Fatalf("missing action %s: %v", action, s.actions)
	return nil
}

func (f *adminFixture) click(actions ...string) {
	f.t.Helper()
	for _, a := range actions {
		f.handle(f.t.Context(), update{Callback: f.query(a)})
	}
}

func (f *adminFixture) open() {
	f.t.Helper()
	f.send(-1001, "/admin@GuardBot")
	if f.link != "https://t.me/GuardBot?start=admin_1001" {
		f.t.Fatalf("invalid link %q", f.link)
	}
	f.send(7, "/start admin_1001")
	if !strings.Contains(f.last, "群组管理") {
		f.t.Fatal(f.last)
	}
}

func TestAdminAccess(t *testing.T) {
	f := adminBot(t)
	if len(f.scopes) != 3 || f.scopes["all_group_chats"] != "/report/help" || !strings.Contains(f.scopes["all_chat_administrators"], "/admin/stats") {
		t.Fatal(f.scopes)
	}
	f.role = "member"
	f.send(-1001, "/admin")
	f.send(7, "/start admin_1001")
	if f.link != "" || f.panels[7] != nil {
		t.Fatal("member opened admin menu")
	}
	f.role = "administrator"
	f.open()
	q := f.query("guard")
	q.From.ID = 8
	f.callback(t.Context(), q)
	if f.alert == "" {
		t.Fatal("another user reused session")
	}
	f.click("guard")
	stale := f.query("set:guard:off")
	f.click("home")
	f.callback(t.Context(), stale)
	if f.alert == "" {
		t.Fatal("accepted stale button")
	}
	f.limited = true
	f.click("guard", "set:guard:off")
	if p, _ := f.policy(-1001); p.Disabled || f.alert == "" {
		t.Fatal("read-only admin modified settings")
	}
	f.limited = false
	f.role = "member"
	f.click("set:guard:off")
	if p, _ := f.policy(-1001); p.Disabled || f.panels[7] != nil {
		t.Fatal("lost admin permissions ignored")
	}
	f.role = "creator"
	f.open()
	f.click("words", "add:words")
	f.role = "member"
	f.send(7, "blocked")
	if p, _ := f.policy(-1001); len(p.Keywords) != 0 {
		t.Fatal("revoked admin submitted input")
	}
	f.role = "creator"
	f.open()
	f.panels[7].until = time.Now().Add(-time.Second)
	f.click("guard")
	if f.alert == "" {
		t.Fatal("accepted expired button")
	}
}

func TestAdminControls(t *testing.T) {
	f := adminBot(t)
	f.open()
	f.click("guard", "set:guard:off", "set:guard:on", "home", "action", "set:action:delete", "home", "reports", "set:votes:6", "home", "builtin", "set:builtin:off", "home")
	for _, item := range []struct{ kind, value string }{{"words", "加群:返现"}, {"regex", `(?i)scam:\d+`}, {"white", "1234"}, {"black", "5678"}} {
		f.click(item.kind, "add:"+item.kind)
		if item.kind == "regex" {
			f.send(7, ".*")
			if f.panels[7].input != "regex" {
				t.Fatal("accepted empty-match pattern")
			}
		}
		f.send(7, item.value)
		f.click("home")
	}
	p, _ := f.policy(-1001)
	other, _ := f.policy(-1002)
	if p.Disabled || p.Action != "delete" || p.Threshold != 6 || p.rules.builtin || !p.exempt(1234) || !p.blocked(5678) || p.rules.checkContent("加群:返现", nil) != "keyword" || p.rules.checkContent("Scam:89", nil) != "regex" {
		t.Fatalf("incorrect policy %+v", p)
	}
	if other.Action != "ban" || other.Threshold != 4 || !other.rules.builtin || other.blocked(5678) || other.exempt(1234) || other.rules.checkContent("加群:返现", nil) != "" {
		t.Fatal("group settings leaked")
	}
	f.click("words", "remove:words:加群:返现", "home", "permissions", "home", "stats", "home", "recent", "home", "add:unban")
	f.send(7, "88")
	if f.unbans > 0 {
		t.Fatal("unban without confirmation")
	}
	f.click("free:88")
	p, _ = f.policy(-1001)
	if len(p.Keywords) != 0 || f.unbans != 1 {
		t.Fatal("removal/unban failed")
	}
	f.click("close")
	if f.panels[7] != nil {
		t.Fatal("menu still active")
	}
}

func TestPrivateGroupSelection(t *testing.T) {
	f := adminBot(t)
	f.config.owners = map[int64]bool{7: true}
	f.config.chats = map[int64]bool{-1001: true}
	f.send(-1001, "hello")
	f.send(-1002, "hello")
	f.send(7, "/admin")
	if len(f.known) != 1 {
		t.Fatal("ignored allowlist")
	}
	f.click("group:-1001")
	f.track(f.known[-1001], "left")
	f.click("words")
	if f.panels[7] != nil || f.alert == "" {
		t.Fatal("allowed removed group")
	}
}
