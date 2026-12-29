package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"reflect"
	"strings"
	"testing"
	"time"
)

const reportUpdate = `{"message":{"chat":{"id":-1001,"type":"supergroup"},"message_id":21,"from":{"id":9},"text":"%s",
	"reply_to_message":{"chat":{"id":-1001,"type":"supergroup"},"message_id":20,"from":{"id":8},"text":"hello"}}}`

type reportFixture struct {
	bot
	t        *testing.T
	basic    bool
	status   map[int64]string
	checked  map[int64]int
	polls    int
	question string
	mutes    int
	bans     int
	deleted  map[int64]int
}

func newReportFixture(t *testing.T) *reportFixture {
	f := &reportFixture{t: t, status: map[int64]string{6: "left"}, checked: map[int64]int{}, deleted: map[int64]int{}}
	f.config.rules = &rules{builtin: true}
	f.api = newTelegram("123:test")
	f.api.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var a struct {
			ChatID      int64   `json:"chat_id"`
			UserID      int64   `json:"user_id"`
			MessageID   int64   `json:"message_id"`
			Anonymous   *bool   `json:"is_anonymous"`
			Protected   bool    `json:"protect_content"`
			Period      int     `json:"open_period"`
			Reply       message `json:"reply_parameters"`
			Question    string
			Options     []struct{ Text string }
			Permissions map[string]bool
		}
		if err := json.NewDecoder(req.Body).Decode(&a); err != nil || (a.ChatID != -1001 && path.Base(req.URL.Path) != "getMe") {
			t.Fatalf("bad request to %s: %+v (%v)", req.URL.Path, a, err)
		}
		result := "true"
		switch method := path.Base(req.URL.Path); method {
		case "getMe":
			result = `{"id":123,"is_bot":true,"username":"GroupBot"}`
		case "getChatMember":
			f.checked[a.UserID]++
			status := f.status[a.UserID]
			if status == "" {
				status = "member"
			}
			result = fmt.Sprintf(`{"user":{"id":%d},"status":"%s"}`, a.UserID, status)
		case "sendPoll":
			f.polls++
			f.question = a.Question
			if strings.Contains(a.Question, "移出") != f.basic || strings.Contains(a.Question, "禁言") == f.basic {
				t.Errorf("wrong action in poll question: %s", a.Question)
			}
			if a.Anonymous == nil || *a.Anonymous || !a.Protected || a.Period != 600 || a.Reply.ID != 20 ||
				len(a.Options) != 2 || a.Options[0].Text != "赞成" || a.Options[1].Text != "反对" {
				t.Errorf("unexpected poll: %+v", a)
			}
			result = `{"message_id":22,"chat":{"id":-1001,"type":"supergroup"},"poll":{"id":"P","is_closed":false}}`
		case "stopPoll":
			if a.MessageID != 22 {
				t.Errorf("stopped wrong poll: %d", a.MessageID)
			}
			result = `{"id":"P","is_closed":true}`
		case "sendMessage":
			result = `{"message_id":23,"chat":{"id":-1001,"type":"supergroup"}}`
		case "restrictChatMember":
			f.mutes++
			if canSend, ok := a.Permissions["can_send_messages"]; f.basic || a.UserID != 8 || !ok || canSend {
				t.Errorf("unexpected mute: %+v", a)
			}
		case "banChatMember":
			f.bans++
			if !f.basic || a.UserID != 8 {
				t.Errorf("unexpected removal: %+v", a)
			}
		case "deleteMessage":
			f.deleted[a.MessageID]++
		default:
			t.Errorf("unexpected method %s", method)
		}
		if f.basic {
			result = strings.ReplaceAll(result, `"supergroup"`, `"group"`)
		}
		body := io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + `}`))
		return &http.Response{StatusCode: 200, Body: body}, nil
	})
	return f
}

func (f *reportFixture) send(raw string) {
	if f.basic {
		raw = strings.ReplaceAll(raw, `"supergroup"`, `"group"`)
	}
	var u update
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		f.t.Fatal(err)
	}
	f.handle(f.t.Context(), u)
}

func (f *reportFixture) vote(id int, options string) {
	f.send(fmt.Sprintf(`{"poll_answer":{"poll_id":"P","user":{"id":%d,"is_bot":%t},"option_ids":[%s]}}`, id, id == 7, options))
}

func TestReportVotes(t *testing.T) {
	f := newReportFixture(t)
	f.send(fmt.Sprintf(reportUpdate, "/report"))
	if f.polls != 1 || f.checked[8] == 0 || f.checked[9] == 0 {
		t.Fatalf("polls=%d membership checks=%v", f.polls, f.checked)
	}
	f.send(`{"poll":{"id":"P","is_closed":false,"options":[{"text":"赞成","voter_count":6}]}}`)
	f.vote(5, "1")
	for _, id := range []int{6, 7, 8, 1, 1, 2, 3} { // outsider, bot, target, duplicate, three distinct approvals
		f.vote(id, "0")
	}
	f.vote(3, "")
	f.vote(4, "0")
	if f.mutes != 0 || len(f.deleted) != 0 {
		t.Fatal("acted before four distinct active approvals")
	}
	f.vote(3, "0")
	if f.mutes != 1 || !reflect.DeepEqual(f.deleted, map[int64]int{20: 1, 21: 1}) {
		t.Fatalf("mutes=%d deleted=%v", f.mutes, f.deleted)
	}
	for _, id := range []int64{1, 2, 3, 4} {
		if f.checked[id] == 0 {
			t.Errorf("voter %d not checked", id)
		}
	}
	f.vote(5, "0")
	if f.mutes != 1 || f.deleted[20] != 1 || f.deleted[21] != 1 {
		t.Fatal("acted twice")
	}
}

func TestReportBasicGroup(t *testing.T) {
	for _, status := range []string{"member", "administrator"} {
		t.Run(status, func(t *testing.T) {
			f := newReportFixture(t)
			f.basic = true
			f.send(fmt.Sprintf(reportUpdate, "举报"))
			for _, id := range []int{1, 1, 2, 3} {
				f.vote(id, "0")
			}
			if f.polls != 1 || f.bans != 0 || len(f.deleted) != 0 {
				t.Fatalf("before fourth vote: polls=%d bans=%d deleted=%v", f.polls, f.bans, f.deleted)
			}
			f.status[8] = status
			f.vote(4, "0")
			if status == "administrator" {
				if f.bans != 0 || len(f.deleted) != 0 {
					t.Fatal("acted against a newly promoted administrator")
				}
				return
			}
			if f.bans != 1 || !reflect.DeepEqual(f.deleted, map[int64]int{20: 1, 21: 1}) {
				t.Fatalf("bans=%d deleted=%v", f.bans, f.deleted)
			}
			f.vote(5, "0")
			if f.bans != 1 || f.deleted[20] != 1 || f.deleted[21] != 1 {
				t.Fatal("acted twice")
			}
		})
	}
}

func TestReportGuards(t *testing.T) {
	for _, test := range []string{"dry run", "exempt", "closed", "promoted"} {
		t.Run(test, func(t *testing.T) {
			f := newReportFixture(t)
			f.config.dryRun = test == "dry run"
			f.config.exempt = map[int64]bool{8: test == "exempt"}
			f.send(fmt.Sprintf(reportUpdate, "举报"))
			want := 1
			if f.config.dryRun || f.config.exempt[8] {
				want = 0
			}
			if f.polls != want {
				t.Fatalf("got %d polls, want %d", f.polls, want)
			}
			duplicate := strings.NewReplacer(`"message_id":21`, `"message_id":24`, `"id":9`, `"id":10`)
			f.send(duplicate.Replace(fmt.Sprintf(reportUpdate, "/report")))
			if f.polls != want {
				t.Fatal("created a duplicate poll")
			}
			for id := 1; id <= 3; id++ {
				f.vote(id, "0")
			}
			if test == "closed" {
				f.send(`{"poll":{"id":"P","is_closed":true}}`)
			}
			if test == "promoted" {
				f.status[8] = "administrator"
			}
			f.vote(4, "0")
			if f.mutes != 0 || len(f.deleted) != 0 {
				t.Errorf("mutes=%d deleted=%v", f.mutes, f.deleted)
			}
		})
	}
}

func TestReportRoutingAndExpiry(t *testing.T) {
	f := newReportFixture(t)
	f.send(fmt.Sprintf(reportUpdate, "/report@OtherBot"))
	cmd := fmt.Sprintf(reportUpdate, "/report@groupbot")
	f.send(strings.Replace(cmd, `"message":`, `"edited_message":`, 1))
	f.send(strings.Replace(cmd, `"message_id":20`, `"message_id":20,"sender_chat":{"id":-1001}`, 1))
	f.send(strings.Replace(cmd, `"reply_to_message":{"chat":{"id":-1001`, `"reply_to_message":{"chat":{"id":-1002`, 1))
	f.send(strings.Replace(cmd, `"id":9`, `"id":8`, 1))
	f.send(strings.Replace(cmd, `"id":9`, `"id":6`, 1))
	if f.polls != 0 {
		t.Fatal("accepted invalid report")
	}
	f.send(cmd)
	if f.polls != 1 {
		t.Fatal("missed addressed report")
	}
	for _, voter := range []int{9, 2, 3} {
		f.vote(voter, "0")
	}
	f.reports["P"].expires = time.Now().Add(-time.Second)
	f.vote(4, "0")
	f.expireReports(time.Now())
	if f.mutes != 0 || len(f.deleted) != 0 || len(f.reports) != 0 {
		t.Fatal("expired poll was acted on or retained")
	}
}

func TestReportPolicySnapshot(t *testing.T) {
	f := newReportFixture(t)
	f.db = moderationDB(t)
	if err := f.saveSettings(-1001, settings{Threshold: 3, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	f.send(fmt.Sprintf(reportUpdate, "/report"))
	if !strings.Contains(f.question, "满 3 名群成员") {
		t.Fatalf("wrong threshold: %s", f.question)
	}
	f.vote(1, "0")
	if err := f.saveSettings(-1001, settings{Threshold: 2, Action: "ban"}); err != nil {
		t.Fatal(err)
	}
	f.vote(2, "0")
	if f.mutes != 0 || f.bans != 0 || len(f.deleted) != 0 {
		t.Fatal("changed threshold retroactively")
	}
	f.vote(3, "0")
	if f.mutes != 1 || f.bans != 0 || f.deleted[20] != 1 || f.deleted[21] != 1 {
		t.Fatalf("did not honor ballot: mutes=%d bans=%d deleted=%v", f.mutes, f.bans, f.deleted)
	}
	events, err := f.db.recent(-1001)
	if err != nil || len(events) != 1 || events[0].At <= 0 || events[0].User != 8 || events[0].Reason != "report" ||
		events[0].Action != "mute" || !events[0].Success || !events[0].Deleted {
		t.Fatalf("wrong report record: %+v (%v)", events, err)
	}
}

func TestReportPolicyChanges(t *testing.T) {
	for name, changed := range map[string]settings{
		"disabled": {Disabled: true}, "dry run": {DryRun: true},
		"reports off": {ReportsOff: true}, "new exemption": {White: []int64{8}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReportFixture(t)
			f.db = moderationDB(t)
			if err := f.saveSettings(-1001, settings{Threshold: 2}); err != nil {
				t.Fatal(err)
			}
			f.send(fmt.Sprintf(reportUpdate, "/report"))
			f.vote(1, "0")
			if err := f.saveSettings(-1001, changed); err != nil {
				t.Fatal(err)
			}
			f.vote(2, "0")
			f.send(fmt.Sprintf(reportUpdate, "举报"))
			if f.polls != 1 || len(f.reports) != 0 || f.mutes != 0 || f.bans != 0 || len(f.deleted) != 0 {
				t.Fatalf("did not cancel: polls=%d pending=%v mutes=%d bans=%d deleted=%v", f.polls, f.reports, f.mutes, f.bans, f.deleted)
			}
			if events, err := f.db.recent(-1001); err != nil || len(events) != 0 {
				t.Fatalf("unexpected report record: %+v (%v)", events, err)
			}
		})
	}
}
