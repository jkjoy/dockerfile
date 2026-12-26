package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
		t.Fatalf("unexpected command registration: %+v", reg)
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
