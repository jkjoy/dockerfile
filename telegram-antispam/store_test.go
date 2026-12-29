package main

import (
	"reflect"
	"testing"
)

func TestStoreSettingsRoundTrip(t *testing.T) {
	path := t.TempDir() + "/state.db"
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()

	if got, err := s.load(42); err != nil {
		t.Fatal(err)
	} else if !reflect.DeepEqual(got, settings{}) {
		t.Fatalf("missing settings = %#v", got)
	}
	want := settings{
		Disabled: true, DryRun: true, ReportsOff: true, BuiltinOff: true,
		Action: "mute", Threshold: 3,
		Keywords: []string{"a", "b"}, Patterns: []string{"a+"},
		White: []int64{1, 2}, Black: []int64{3, 4},
	}
	if err := s.save(42, want); err != nil {
		t.Fatal(err)
	}
	if got, err := s.load(42); err != nil {
		t.Fatal(err)
	} else if !reflect.DeepEqual(got, want) {
		t.Fatalf("settings = %#v, want %#v", got, want)
	}
	want.Action = "ban"
	if err := s.save(42, want); err != nil {
		t.Fatal(err)
	}
	if got, err := s.load(42); err != nil {
		t.Fatal(err)
	} else if !reflect.DeepEqual(got, want) {
		t.Fatalf("updated settings = %#v, want %#v", got, want)
	}

	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if got, err := s.load(42); err != nil {
		t.Fatal(err)
	} else if !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened settings = %#v, want %#v", got, want)
	}
}

func TestStoreEventsStatsAndRecent(t *testing.T) {
	s, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()

	events := []event{
		{At: 1, User: 1, Action: "unban", Success: true},
		{At: 2, User: 2, Reason: "ban", Action: "ban", Deleted: true, Success: true},
		{At: 3, User: 3, Reason: "ban-fail", Action: "ban", Deleted: true},
		{At: 4, User: 4, Reason: "mute", Action: "mute", Deleted: true, Success: true},
		{At: 5, User: 5, Reason: "mute-fail", Action: "mute", Deleted: false},
		{At: 6, User: 6, Reason: "delete", Action: "delete", Deleted: true, Success: true},
	}
	for _, e := range events {
		if err := s.record(7, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.record(8, event{At: 100, Action: "ban", Success: true}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.stats(7, 2); err != nil {
		t.Fatal(err)
	} else {
		want := totals{Hits: 5, Deleted: 4, Banned: 1, Muted: 1}
		if got != want {
			t.Fatalf("stats = %#v, want %#v", got, want)
		}
	}
	if got, err := s.stats(7, 100); err != nil {
		t.Fatal(err)
	} else if got != (totals{}) {
		t.Fatalf("future stats = %#v", got)
	}

	for i := 0; i < 12; i++ {
		if err := s.record(9, event{At: int64(i + 1), User: int64(i + 1), Action: "delete"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.recent(9)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 || got[0].At != 12 || got[9].At != 3 {
		t.Fatalf("recent = %#v", got)
	}
}

func TestStoreGroupsVisibility(t *testing.T) {
	path := t.TempDir() + "/groups.db"
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if err := s.save(-10, settings{Action: "ban"}); err != nil {
		t.Fatal(err)
	}
	if err := s.remember(-20, "second", "group"); err != nil {
		t.Fatal(err)
	}
	if err := s.remember(-10, "first", "supergroup"); err != nil {
		t.Fatal(err)
	}
	groups, err := s.groups()
	if err != nil {
		t.Fatal(err)
	}
	want := []chat{{ID: -20, Title: "second", Type: "group"}, {ID: -10, Title: "first", Type: "supergroup"}}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("groups = %#v, want %#v", groups, want)
	}
	if err := s.forget(-20); err != nil {
		t.Fatal(err)
	}
	groups, err = s.groups()
	if err != nil {
		t.Fatal(err)
	}
	want = []chat{{ID: -10, Title: "first", Type: "supergroup"}}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("visible groups = %#v, want %#v", groups, want)
	}
	if got, err := s.load(-10); err != nil {
		t.Fatal(err)
	} else if got.Action != "ban" {
		t.Fatalf("forget altered settings: %#v", got)
	}
}
