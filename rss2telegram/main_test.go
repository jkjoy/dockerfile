package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestTelegramMenu(t *testing.T) {
	type request struct {
		method   string
		Scope    struct{ Type string }
		Commands []struct{ Command string }
		Chat     int64  `json:"chat_id"`
		Message  int64  `json:"message_id"`
		Query    string `json:"callback_query_id"`
		Markup   struct {
			Rows [][]button `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	calls := make(chan request, 10)
	next := func() request {
		t.Helper()
		select {
		case req := <-calls:
			return req
		default:
			t.Fatal("missing Telegram API request")
			return request{}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := request{method: r.URL.Path}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		calls <- req
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	api := telegram(server.URL + "/")
	b := load(t.TempDir(), map[int64]bool{7: true})
	api.registerCommands()
	reg := next()
	var commands []string
	for _, c := range reg.Commands {
		commands = append(commands, c.Command)
	}
	if reg.method != "/setMyCommands" || reg.Scope.Type != "all_private_chats" ||
		!slices.Contains(commands, "menu") || !slices.Contains(commands, "list") {
		t.Fatalf("unexpected private command registration: %+v", reg)
	}
	groupReg := next()
	if groupReg.method != "/setMyCommands" || groupReg.Scope.Type != "all_chat_administrators" {
		t.Fatalf("unexpected group admin command registration: %+v", groupReg)
	}

	process := func(raw string) {
		t.Helper()
		var u update
		if err := json.Unmarshal([]byte(raw), &u); err != nil {
			t.Fatal(err)
		}
		api.respond(u, b.handle(u))
	}
	process(`{"message":{"chat":{"type":"private","id":7},"text":"/start"}}`)
	start := next()
	if start.method != "/sendMessage" || start.Chat != 7 {
		t.Fatalf("unexpected menu destination: %+v", start)
	}
	data := buttonData(t, reply{keyboard: start.Markup.Rows}, "📋 我的订阅")
	process(fmt.Sprintf(`{"callback_query":{"id":"abc","from":{"id":7},"message":{"message_id":42,"chat":{"type":"private","id":7}},"data":%q}}`, data))
	if ack := next(); ack.method != "/answerCallbackQuery" || ack.Query != "abc" {
		t.Fatalf("unexpected callback acknowledgement: %+v", ack)
	}
	edit := next()
	if edit.method != "/editMessageText" || edit.Chat != 7 || edit.Message != 42 {
		t.Fatalf("expected an in-place menu update: %+v", edit)
	}
	buttonData(t, reply{keyboard: edit.Markup.Rows}, "➕ 添加订阅")

	process(`{"callback_query":{"id":"denied","from":{"id":8},"message":{"message_id":43,"chat":{"type":"private","id":8}},"data":"menu"}}`)
	if ack := next(); ack.Query != "denied" || len(calls) != 0 {
		t.Fatal("a blocked callback should only be acknowledged")
	}
	api.send(7, 0, reply{text: "文章"})
	if post := next(); post.method != "/sendMessage" || post.Markup.Rows != nil {
		t.Fatal("notifications should have no menu")
	}
}

func TestCallbackAccess(t *testing.T) {
	b := load(t.TempDir(), map[int64]bool{7: true})
	b.command(7, "https://example.org/feed")
	remove := buttonData(t, b.command(7, "/remove"), "退订 #1")
	confirm := buttonData(t, b.callback(7, remove), "确认退订")
	for _, raw := range []string{
		`{"id":"x","from":{"id":8},"message":{"message_id":1,"chat":{"type":"private","id":7}}}`,
		`{"id":"x","from":{"id":7},"message":{"message_id":1,"chat":{"type":"group","id":7}}}`,
		`{"id":"x","from":{"id":7},"inline_message_id":"42"}`,
	} {
		var u update
		if err := json.Unmarshal([]byte(raw), &u.Callback); err != nil {
			t.Fatal(err)
		}
		u.Callback.Data = confirm
		if out := b.handle(u); out.text != "" || len(b.feeds) != 1 {
			t.Fatalf("accepted callback from %s", raw)
		}
	}
}

func TestGroupAdminOnlyAndPersistence(t *testing.T) {
	dir := t.TempDir()
	b := load(dir, nil)
	const groupID int64 = -1001234567890
	const adminID int64 = 101
	const memberID int64 = 202

	mkGroupMsg := func(fromID int64, text string, isAdmin bool) update {
		var u update
		u.Message.ID = 10
		u.Message.From.ID = fromID
		u.Message.Chat.ID = groupID
		u.Message.Chat.Type = "supergroup"
		u.Message.Text = text
		u.isAdmin = isAdmin
		u.botUsername = "rsstzbot"
		return u
	}

	// Plain chat messages and URLs in groups must be ignored, even from admins.
	for _, text := range []string{"hello everyone", "https://example.org/feed.xml", "example.org", "/unknown", "/add@otherbot https://example.org/feed.xml"} {
		u := mkGroupMsg(adminID, text, true)
		if out := b.handle(u); out.text != "" {
			t.Fatalf("expected group message %q to be ignored, got %q", text, out.text)
		}
		if _, _, ok := b.addRequest(u); ok {
			t.Fatalf("expected group message %q not to trigger addRequest", text)
		}
	}

	// Regular member cannot run group commands or trigger discovery.
	memberAdd := mkGroupMsg(memberID, "/add https://example.org/feed.xml", false)
	if _, _, ok := b.addRequest(memberAdd); ok {
		t.Fatal("non-admin should not trigger addRequest in group")
	}
	if out := b.handle(memberAdd); !strings.Contains(out.text, "仅限群主和群管理员") || len(b.feeds) != 0 {
		t.Fatalf("expected admin-only denial for member /add, got %q (feeds=%d)", out.text, len(b.feeds))
	}
	// Bare /start from non-admin stays silent to avoid colliding with other bots.
	if out := b.handle(mkGroupMsg(memberID, "/start", false)); out.text != "" {
		t.Fatalf("expected bare /start from non-admin to be silent, got %q", out.text)
	}

	// Admin can trigger discovery and manage subscriptions (including @bot mention).
	adminAdd := mkGroupMsg(adminID, "/add@rsstzbot https://example.org/feed.xml", true)
	if chat, raw, ok := b.addRequest(adminAdd); !ok || chat != groupID || raw != "https://example.org/feed.xml" {
		t.Fatalf("expected admin /add@rsstzbot to trigger addRequest, got chat=%d raw=%q ok=%v", chat, raw, ok)
	}
	added := b.handle(adminAdd)
	if !strings.Contains(added.text, "已添加订阅 #1") || len(b.feeds) != 1 {
		t.Fatalf("expected admin /add to succeed, got %q", added.text)
	}

	// Anonymous group admin (sender_chat.id == chat.id) can also manage subscriptions.
	anonMenu := mkGroupMsg(1087968824, "/menu", true)
	anonMenu.Message.SenderChat.ID = groupID
	if out := b.handle(anonMenu); !strings.Contains(out.text, "群组模式") {
		t.Fatalf("expected anonymous admin /menu to open group menu, got %q", out.text)
	}

	// Non-admin clicking inline buttons gets an alert and cannot unsubscribe.
	rmMenu := b.handle(mkGroupMsg(adminID, "/remove", true))
	rmData := buttonData(t, rmMenu, "退订 #1")
	var memberClick update
	memberClick.Callback = &struct {
		ID      string
		From    struct{ ID int64 }
		Message message
		Data    string
	}{
		ID:   "cb-member",
		From: struct{ ID int64 }{ID: memberID},
		Data: rmData,
	}
	memberClick.Callback.Message.ID = 55
	memberClick.Callback.Message.Chat.ID = groupID
	memberClick.Callback.Message.Chat.Type = "supergroup"
	memberClick.isAdmin = false
	denied := b.handle(memberClick)
	if denied.alert == "" || denied.text != "" || len(b.feeds) != 1 {
		t.Fatalf("expected alert-only denial for member button click, got %+v", denied)
	}

	// Persistence roundtrip with negative group chat_id.
	b = load(dir, nil)
	if f := b.feeds[1]; f == nil || f.Users[groupID] != 0 {
		t.Fatalf("expected negative group ID to survive reload, got %+v", f)
	}

	// Group-to-supergroup migration moves subscriptions cleanly.
	const newGroupID int64 = -1009999999999
	var mig update
	mig.Message.Chat.ID = groupID
	mig.Message.Chat.Type = "group"
	mig.Message.MigrateToChat = newGroupID
	b.handle(mig)
	b = load(dir, nil)
	if f := b.feeds[1]; f == nil {
		t.Fatal("feed disappeared after migration")
	} else if _, oldExists := f.Users[groupID]; oldExists {
		t.Fatal("old group ID still present after migration")
	} else if _, newExists := f.Users[newGroupID]; !newExists {
		t.Fatal("new supergroup ID missing after migration")
	}

	// Admin can confirm unsubscribe via inline buttons on migrated supergroup.
	rmAfterMig := b.handle(update{
		Message: message{ID: 11, Chat: struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}{ID: newGroupID, Type: "supergroup"}, Text: "/remove"},
		isAdmin: true,
	})
	askData := buttonData(t, rmAfterMig, "退订 #1")
	adminClick := func(data string) reply {
		var u update
		u.Callback = &struct {
			ID      string
			From    struct{ ID int64 }
			Message message
			Data    string
		}{ID: "cb-admin", From: struct{ ID int64 }{ID: adminID}, Data: data}
		u.Callback.Message.ID = 56
		u.Callback.Message.Chat.ID = newGroupID
		u.Callback.Message.Chat.Type = "supergroup"
		u.isAdmin = true
		return b.handle(u)
	}
	confirmData := buttonData(t, adminClick(askData), "确认退订")
	res := adminClick(confirmData)
	if !strings.Contains(res.text, "已取消订阅 #1") || len(b.feeds) != 0 {
		t.Fatalf("expected admin confirm to remove group feed, got %q (feeds=%d)", res.text, len(b.feeds))
	}
}

func TestIsGroupAdminAPIAndCallbackAlert(t *testing.T) {
	var ackAlert bool
	var ackText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/getChatMember":
			var req struct {
				ChatID int64 `json:"chat_id"`
				UserID int64 `json:"user_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.UserID {
			case 1:
				fmt.Fprint(w, `{"ok":true,"result":{"status":"creator"}}`)
			case 2:
				fmt.Fprint(w, `{"ok":true,"result":{"status":"administrator"}}`)
			default:
				fmt.Fprint(w, `{"ok":true,"result":{"status":"member"}}`)
			}
		case "/answerCallbackQuery":
			var req struct {
				Text      string `json:"text"`
				ShowAlert bool   `json:"show_alert"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			ackAlert = req.ShowAlert
			ackText = req.Text
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		default:
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	}))
	defer srv.Close()

	api := telegram(srv.URL + "/")
	if !api.isGroupAdmin(-1001, 1) || !api.isGroupAdmin(-1001, 2) {
		t.Fatal("expected creator and administrator to pass isGroupAdmin")
	}
	if api.isGroupAdmin(-1001, 3) || api.isGroupAdmin(1001, 1) {
		t.Fatal("expected regular member and non-group chat to fail isGroupAdmin")
	}

	var u update
	u.Callback = &struct {
		ID      string
		From    struct{ ID int64 }
		Message message
		Data    string
	}{ID: "cb-1"}
	u.Callback.Message.Chat.ID = -1001
	u.Callback.Message.ID = 9
	api.respond(u, reply{alert: "仅限群主和群管理员操作。"})
	if !ackAlert || !strings.Contains(ackText, "仅限群主和群管理员") {
		t.Fatalf("expected callback alert response, got alert=%v text=%q", ackAlert, ackText)
	}
}
