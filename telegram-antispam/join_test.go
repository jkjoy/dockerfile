package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type joinFixture struct {
	bot
	t                                  *testing.T
	change                             membership
	status, fail, right, wrong         string
	questions, deleted, kicks, answers int
}

func newJoinFixture(t *testing.T) *joinFixture {
	t.Helper()
	f := &joinFixture{t: t, status: "member"}
	f.db = moderationDB(t)
	f.config.rules = &rules{builtin: true}
	f.api = newTelegram("123:test")
	raw := fmt.Sprintf(`{"chat_member":{"chat":{"id":-1001,"type":"supergroup","title":"群"},"date":%d,"old_chat_member":{"user":{"id":8},"status":"left"},"new_chat_member":{"user":{"id":8,"first_name":"<A&B>"},"status":"member"}}}`, time.Now().Unix())
	var u update
	if err := json.Unmarshal([]byte(raw), &u); err != nil || u.Member == nil {
		t.Fatal("invalid join update")
	}
	f.change = *u.Member
	f.api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var a struct {
			Chat       int64 `json:"chat_id"`
			User       int64 `json:"user_id"`
			Message    int64 `json:"message_id"`
			OnlyBanned bool  `json:"only_if_banned"`
			Text       string
			Markup     struct {
				Rows [][]map[string]string `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		if err := json.NewDecoder(req.Body).Decode(&a); err != nil {
			t.Fatal(err)
		}
		method := path.Base(req.URL.Path)
		if method != "answerCallbackQuery" && a.Chat != -1001 {
			t.Fatalf("wrong group for %s", method)
		}
		result := "true"
		switch method {
		case "sendMessage":
			f.questions++
			m := regexp.MustCompile(`<b>(\d+) ([+−]) (\d+) = \?</b>`).FindStringSubmatch(a.Text)
			if len(m) != 4 || !strings.Contains(a.Text, "&lt;A&amp;B&gt;") || !strings.Contains(a.Text, "tg://user?id=8") || len(a.Markup.Rows) != 1 || len(a.Markup.Rows[0]) != 4 {
				t.Fatalf("invalid question: %+v", a)
			}
			x, _ := strconv.Atoi(m[1])
			y, _ := strconv.Atoi(m[3])
			if m[2] == "−" {
				y = -y
			}
			seen := make(map[string]bool)
			f.right, f.wrong = "", ""
			for _, key := range a.Markup.Rows[0] {
				text, data := key["text"], key["callback_data"]
				if seen[text] || !strings.HasPrefix(data, "join:") || len(data) > 64 {
					t.Fatalf("invalid answer %+v", key)
				}
				seen[text] = true
				if text == strconv.Itoa(x+y) {
					f.right = data
				} else {
					f.wrong = data
				}
			}
			if f.right == "" || f.wrong == "" {
				t.Fatal("missing answer")
			}
			result = fmt.Sprintf(`{"message_id":%d,"chat":{"id":-1001,"type":"supergroup"}}`, f.questions)
		case "getChatMember":
			if a.User != 8 {
				t.Fatal("wrong lookup")
			}
			result = fmt.Sprintf(`{"user":{"id":8},"status":%q}`, f.status)
		case "deleteMessage":
			if a.Message != int64(f.questions) {
				t.Fatal("wrong prompt deleted")
			}
			f.deleted++
		case "unbanChatMember", "banChatMember":
			if a.User != 8 || a.OnlyBanned || (method == "banChatMember") != (f.change.Chat.Type == "group") {
				t.Fatal("unsafe kick")
			}
			f.kicks++
		case "answerCallbackQuery":
			f.answers++
		default:
			t.Fatal(method)
		}
		body := `{"ok":true,"result":` + result + `}`
		if method == f.fail {
			body = `{"ok":false,"error_code":400}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return f
}

func (f *joinFixture) join() { f.handle(f.t.Context(), update{Member: &f.change}) }
func (f *joinFixture) answer(uid, msg int64, data string) {
	f.handle(f.t.Context(), update{Callback: &callbackQuery{ID: "answer", From: user{ID: uid}, Data: data, Message: &message{ID: msg, Chat: f.change.Chat}}})
}

func TestJoinOnlyOwnQuestion(t *testing.T) {
	f := newJoinFixture(t)
	f.join()
	f.join()
	f.answer(9, 1, f.wrong)
	f.answer(8, 2, f.wrong)
	f.answer(8, 1, f.right+"0")
	f.answer(8, 1, "join:invalid:1")
	if f.questions != 1 || f.kicks != 0 || f.deleted != 0 || len(f.joins) != 1 {
		t.Fatal("accepted a forged or duplicate event")
	}
	f.answer(8, 1, f.right)
	f.answer(8, 1, f.wrong)
	if err := f.restoreJoins(); err != nil {
		t.Fatal(err)
	}
	f.expireJoins(t.Context(), time.Now().Add(time.Hour))
	if f.kicks != 0 || f.deleted != 1 || f.answers != 6 || len(f.joins) != 0 {
		t.Fatal("correct answer not final")
	}
}

func TestJoinFailures(t *testing.T) {
	for _, mode := range []string{"wrong", "timeout", "basic", "late"} {
		t.Run(mode, func(t *testing.T) {
			f := newJoinFixture(t)
			if mode == "basic" {
				f.change.Chat.Type = "group"
			}
			f.join()
			f.joins = nil
			if err := f.restoreJoins(); err != nil {
				t.Fatal(err)
			}
			k := joinKey{-1001, 8}
			q := f.joins[k]
			if d := time.Until(q.deadline); d < 59*time.Second || d > time.Minute {
				t.Fatal("wrong duration", d)
			}
			if f.pollSeconds(q.deadline.Add(-11*time.Second)) != 11 || f.pollSeconds(q.deadline) != 0 {
				t.Fatal("poll ignores verification deadline")
			}
			f.expireJoins(t.Context(), q.deadline.Add(-time.Millisecond))
			if f.kicks != 0 {
				t.Fatal("early kick")
			}
			switch mode {
			case "timeout":
				f.expireJoins(t.Context(), q.deadline)
			case "late":
				q.deadline = time.Now().Add(-time.Second)
				f.joins[k] = q
				f.answer(8, 1, f.right)
			default:
				f.answer(8, 1, f.wrong)
			}
			f.answer(8, 1, f.wrong)
			f.expireJoins(t.Context(), q.deadline.Add(time.Minute))
			events, err := f.db.recent(k.group)
			if err != nil || len(events) != 1 || events[0].Action != "kick" || !events[0].Success || f.kicks != 1 || f.deleted != 1 || len(f.joins) != 0 {
				t.Fatalf("bad rejection: %+v", events)
			}
		})
	}
}

func TestJoinSafeguards(t *testing.T) {
	for _, mode := range []string{"admin", "bot", "existing", "exempt", "outside", "dry run", "disabled", "delivery failed", "prompt removed", "promoted", "lookup failed", "left", "banned", "new exemption", "off"} {
		t.Run(mode, func(t *testing.T) {
			f := newJoinFixture(t)
			switch mode {
			case "admin":
				f.change.New.Status = "administrator"
			case "bot":
				f.change.New.User.IsBot = true
			case "existing":
				f.change.Old.Status = "member"
			case "exempt":
				f.config.exempt = map[int64]bool{8: true}
			case "outside":
				f.config.chats = map[int64]bool{-2002: true}
			case "dry run":
				f.config.dryRun = true
			case "disabled":
				if err := f.saveSettings(-1001, settings{JoinOff: true}); err != nil {
					t.Fatal(err)
				}
			case "delivery failed":
				f.fail = "sendMessage"
			case "prompt removed":
				f.fail = "deleteMessage"
			case "promoted":
				f.status = "administrator"
			case "lookup failed":
				f.fail = "getChatMember"
			case "left":
				f.status = "left"
			case "banned":
				f.status = "kicked"
			}
			f.join()
			switch mode {
			case "off", "new exemption":
				cfg := settings{JoinOff: true}
				if mode == "new exemption" {
					cfg = settings{White: []int64{8}}
				}
				if err := f.saveSettings(-1001, cfg); err != nil {
					t.Fatal(err)
				}
			case "admin", "bot", "existing", "exempt", "outside", "dry run", "disabled":
				if f.questions != 0 {
					t.Fatal("unnecessary question")
				}
			}
			f.expireJoins(t.Context(), time.Now().Add(2*time.Minute))
			if f.kicks != 0 || len(f.joins) != 0 {
				t.Fatalf("unsafe action: %d kicks", f.kicks)
			}
		})
	}
}

func TestJoinMenu(t *testing.T) {
	f := adminBot(t)
	f.open()
	f.click("join", "set:join:off")
	if p, _ := f.policy(-1001); !p.JoinOff {
		t.Fatal("cannot disable verification")
	}
	if p, _ := f.policy(-1002); p.JoinOff {
		t.Fatal("disabled verification outside group")
	}
	f.click("set:join:on")
	if p, _ := f.policy(-1001); p.JoinOff {
		t.Fatal("cannot enable verification")
	}
}
