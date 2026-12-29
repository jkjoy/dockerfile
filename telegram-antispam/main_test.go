package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPollEditedSpam(t *testing.T) {
	// End the long poll with a simulated competing consumer after the first batch.
	calls := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/bot123:test/")
		select {
		case calls <- method:
		default:
			t.Error("too many requests")
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected JSON POST")
		}
		var args map[string]any
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			t.Error(err)
		}
		if method == "getUpdates" {
			switch args["offset"] {
			case float64(0):
				if !reflect.DeepEqual(args["allowed_updates"], []any{"message", "edited_message", "my_chat_member", "poll", "poll_answer", "callback_query", "chat_member"}) {
					t.Errorf("unexpected updates: %v", args)
				}
				io.WriteString(w, `{"ok":true,"result":[
					{"update_id":51,"message":{"chat":{"id":-1001234567890,"type":"supergroup"},"from":{"id":12345678901},"message_id":77,"text":"hello"}},
					{"update_id":52,"edited_message":{"chat":{"id":-1001234567890,"type":"supergroup"},"from":{"id":12345678901},"message_id":77,"caption":"点击这里",
					"caption_entities":[{"type":"text_link","url":"https://example.org/"},{"type":"text_link","url":"https://blocked.example/"}]}}
				]}`)
				return
			case float64(53):
			default:
				t.Errorf("wrong offset: %v", args)
			}
			io.WriteString(w, `{"ok":false,"error_code":409}`)
			return
		}
		want := map[string]any{"chat_id": float64(-1001234567890), "user_id": float64(12345678901)}
		if method == "deleteMessage" {
			delete(want, "user_id")
			want["message_id"] = float64(77)
		}
		if !reflect.DeepEqual(args, want) {
			t.Errorf("%s args: %v, want %v", method, args, want)
		}
		if method == "getChatMember" {
			io.WriteString(w, `{"ok":true,"result":{"status":"member","user":{"id":12345678901}}}`)
		} else {
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	defer server.Close()
	r, err := newRules(true, []string{"blocked.example"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := bot{config: config{rules: r}, api: newTelegram("123:test")}
	b.api.endpoint = server.URL + "/bot123:test/"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.run(ctx); err == nil || !strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), "123:test") {
		t.Fatalf("unexpected termination: %v", err)
	}
	close(calls)
	var got []string
	for c := range calls {
		got = append(got, c)
	}
	want := []string{"getUpdates", "getChatMember", "deleteMessage", "banChatMember", "getUpdates"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRateLimitAndShutdown(t *testing.T) {
	api := newTelegram("123:test")
	calls := 0
	api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		body := `{"ok":false,"error_code":429,"parameters":{"retry_after":30}}`
		return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := api.call(ctx, "deleteMessage", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("expected interruptible backoff, got %v after %d calls", err, calls)
	}
}

func TestTokenRedaction(t *testing.T) {
	api := newTelegram("123:private_token")
	api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("failed to reach %s", req.URL)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := api.call(ctx, "getUpdates", nil, nil); err == nil || strings.Contains(err.Error(), "private_token") {
		t.Fatalf("unexpected network error: %v", err)
	}
}

func TestModerationGuards(t *testing.T) {
	r, err := newRules(true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const check = "getChatMember"
	const punish = check + ",deleteMessage,banChatMember"
	tests := []struct {
		name   string
		change func(*message, *config)
		status string
		fail   string
		want   string
	}{
		{"basic group", nil, "member", "", punish},
		{"restricted", nil, "restricted", "", punish},
		{"left after posting", nil, "left", "", punish},
		{"administrator", nil, "administrator", "", check},
		{"creator", nil, "creator", "", check},
		{"already banned", nil, "kicked", "", check + ",deleteMessage"},
		{"unexpected role", nil, "unknown", "", check},
		{"identity unavailable", nil, "member", check, check},
		{"already deleted", nil, "member", "deleteMessage", punish},
		{"ban failed", nil, "member", "banChatMember", punish},
		{"dry run", func(_ *message, c *config) { c.dryRun = true }, "member", "", check},
		{"exempt", func(_ *message, c *config) { c.exempt = map[int64]bool{8: true} }, "", "", ""},
		{"other group", func(_ *message, c *config) { c.chats = map[int64]bool{-234: true} }, "", "", ""},
		{"private", func(m *message, _ *config) { m.Chat.Type = "private" }, "", "", ""},
		{"anonymous", func(m *message, _ *config) { m.SenderChat = &m.Chat }, "", "", ""},
		{"bot", func(m *message, _ *config) { m.From.IsBot = true }, "", "", ""},
		{"no sender", func(m *message, _ *config) { m.From.ID = 0 }, "", "", ""},
		{"clean", func(m *message, _ *config) { m.Text = "hello" }, "", "", ""},
		{"foreign spam", func(m *message, _ *config) { m.Text = "Earn $500 a day! DM me" }, "member", "", punish},
		{"foreign warning", func(m *message, _ *config) { m.Text = "Scam alert: Earn $500 a day! DM me" }, "", "", ""},
		{"hidden contact", func(m *message, _ *config) {
			m.Text = "日赚500，点这里"
			m.Entities = []entity{{Type: "text_link", URL: "https://example.org/"}}
		}, "member", "", punish},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := message{ID: 10, Chat: chat{ID: -123, Type: "group"}, From: user{ID: 8}, Text: "招聘兼职刷单"}
			b := bot{config: config{rules: r}, api: newTelegram("123:test")}
			if tt.change != nil {
				tt.change(&m, &b.config)
			}
			if got := moderationCalls(t, &b, &m, tt.status, tt.fail); got != tt.want {
				t.Errorf("calls %q, want %q", got, tt.want)
			}
		})
	}
}

func moderationCalls(t *testing.T, b *bot, m *message, status, fail string) string {
	t.Helper()
	var calls []string
	b.api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		method := strings.TrimPrefix(req.URL.Path, "/bot123:test/")
		calls = append(calls, method)
		body := `{"ok":true,"result":true}`
		if method == fail {
			body = `{"ok":false,"error_code":400}`
		} else if method == "getChatMember" {
			body = fmt.Sprintf(`{"ok":true,"result":{"status":%q,"user":{"id":8}}}`, status)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	b.handle(t.Context(), update{Message: m})
	return strings.Join(calls, ",")
}

func moderationDB(t *testing.T) *store {
	t.Helper()
	db, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.close() })
	return db
}

func TestGroupModeration(t *testing.T) {
	b := bot{config: config{rules: &rules{builtin: true}}, api: newTelegram("123:test")}
	b.db = moderationDB(t)
	const check = "getChatMember"
	const del = check + ",deleteMessage"
	const mute = del + ",restrictChatMember"
	black := []int64{8}
	for i, tt := range []struct {
		name, kind, status          string
		policy                      settings
		fail, calls, action, reason string
	}{
		{"keyword", "supergroup", "member", settings{Keywords: []string{"hello"}, Action: "delete", ReportsOff: true}, "", del, "delete", "keyword"},
		{"other group", "supergroup", "", settings{}, "", "", "", ""},
		{"blacklist", "supergroup", "member", settings{Black: black}, "deleteMessage", del + ",banChatMember", "ban", "blacklist"},
		{"failed ban", "supergroup", "member", settings{Black: black}, "banChatMember", del + ",banChatMember", "ban", "blacklist"},
		{"mute", "supergroup", "member", settings{Black: black, Action: "mute"}, "", mute, "mute", "blacklist"},
		{"failed mute", "supergroup", "member", settings{Black: black, Action: "mute"}, "restrictChatMember", mute, "mute", "blacklist"},
		{"basic mute", "group", "member", settings{Black: black, Action: "mute"}, "", del, "delete", "blacklist"},
		{"failed deletion", "group", "member", settings{Black: black, Action: "delete"}, "deleteMessage", del, "delete", "blacklist"},
		{"administrator", "group", "administrator", settings{Black: black}, "", check, "", ""},
		{"whitelist", "group", "", settings{Keywords: []string{"hello"}, White: []int64{8}}, "", "", "", ""},
		{"disabled", "group", "", settings{Black: black, Disabled: true}, "", "", "", ""},
		{"dry run", "group", "member", settings{Black: black, DryRun: true}, "", check, "", ""},
		{"invalid policy", "group", "", settings{Black: black, Action: "invalid"}, "", "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			group := -1001 - int64(i)
			if err := b.db.save(group, tt.policy); err != nil {
				t.Fatal(err)
			}
			m := message{ID: 12, Chat: chat{ID: group, Type: tt.kind}, From: user{ID: 8}, Text: "hello"}
			if got := moderationCalls(t, &b, &m, tt.status, tt.fail); got != tt.calls {
				t.Errorf("calls %q, want %q", got, tt.calls)
			}
			events, err := b.db.recent(group)
			if err != nil {
				t.Fatal(err)
			}
			if tt.action == "" {
				if len(events) != 0 {
					t.Errorf("unexpected records: %+v", events)
				}
				return
			}
			if len(events) != 1 || events[0].At <= 0 {
				t.Fatalf("bad records: %+v", events)
			}
			want := event{At: events[0].At, User: 8, Reason: tt.reason, Action: tt.action,
				Deleted: tt.fail != "deleteMessage", Success: tt.fail == "" || (tt.fail == "deleteMessage" && tt.action != "delete")}
			if events[0] != want {
				t.Errorf("got %+v, want %+v", events[0], want)
			}
		})
	}
}

func TestGroupCommandRouting(t *testing.T) {
	f := newReportFixture(t)
	f.db = moderationDB(t)
	f.config.chats = map[int64]bool{-1001: true}
	if err := f.db.save(-1001, settings{Keywords: []string{"/help", "/unknown", "/report"}, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	f.send(`{"my_chat_member":{"chat":{"id":-1002,"type":"group"},"new_chat_member":{"status":"member"}}}`)
	f.send(`{"message":{"message_id":1,"chat":{"id":-1002,"type":"group"},"from":{"id":8},"text":"/help"}}`)
	if len(f.known) != 0 {
		t.Fatal("tracked a disallowed group")
	}
	f.send(`{"my_chat_member":{"chat":{"id":-1001,"type":"supergroup","title":"initial"},"new_chat_member":{"status":"member"}}}`)
	if f.known[-1001].Title != "initial" {
		t.Fatal("missed membership update")
	}
	m := message{Chat: chat{ID: -1001, Type: "supergroup", Title: "new"}, From: user{ID: 8}}
	for i, text := range []string{"/help@GroupBot", "/unknown", "/report extra", "/help@otherbot"} {
		m.ID, m.Text = int64(i+1), text
		f.handle(t.Context(), update{Message: &m})
	}
	if f.known[-1001].Title != "new" {
		t.Fatal("missed group title on message")
	}
	m.ID, m.Text, m.Chat.Title = 5, "/help", "edited"
	f.handle(t.Context(), update{EditedMessage: &m})
	if f.known[-1001].Title != "edited" {
		t.Fatal("missed group title on edit")
	}
	m.ID, m.ForwardOrigin = 6, &struct{}{}
	f.handle(t.Context(), update{Message: &m})
	if !reflect.DeepEqual(f.deleted, map[int64]int{2: 1, 3: 1, 4: 1, 5: 1, 6: 1}) {
		t.Fatalf("unexpected command bypass: deleted=%v", f.deleted)
	}
	f.send(`{"my_chat_member":{"chat":{"id":-1001,"type":"supergroup"},"new_chat_member":{"status":"kicked"}}}`)
	if len(f.known) != 0 {
		t.Fatal("retained removed group")
	}
}

func TestPrivateAndCallbackRouting(t *testing.T) {
	b := bot{api: newTelegram("123:test"), username: "GroupBot"}
	b.db = moderationDB(t)
	var calls []string
	b.api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		method := strings.TrimPrefix(req.URL.Path, "/bot123:test/")
		calls = append(calls, method)
		body := `{"ok":true,"result":true}`
		if method == "sendMessage" {
			body = `{"ok":true,"result":{"message_id":12}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	m := message{ID: 1, Chat: chat{ID: 8, Type: "private"}, From: user{ID: 8}, Text: "/HELP@groupbot"}
	b.handle(t.Context(), update{Message: &m})
	b.handle(t.Context(), update{EditedMessage: &m})
	var u update
	if err := json.Unmarshal([]byte(`{"callback_query":{"id":"expired","from":{"id":8}}}`), &u); err != nil {
		t.Fatal(err)
	}
	u.Message = &m
	b.handle(t.Context(), u)
	m.From.ID = 7
	b.handle(t.Context(), update{Message: &m})
	m.From.ID, m.ForwardOrigin = 8, &struct{}{}
	b.handle(t.Context(), update{Message: &m})
	if !reflect.DeepEqual(calls, []string{"sendMessage", "answerCallbackQuery"}) {
		t.Fatalf("unexpected private or callback routing: %v", calls)
	}
}
