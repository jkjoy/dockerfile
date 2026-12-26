package main

import (
	"fmt"
	"strings"
	"testing"
)

func buttonData(t *testing.T, r reply, label string) string {
	t.Helper()
	for _, row := range r.keyboard {
		for _, btn := range row {
			if btn.Text == label {
				if len(btn.Data) == 0 || len(btn.Data) > 64 {
					t.Fatalf("%q has %d bytes of callback data", label, len(btn.Data))
				}
				return btn.Data
			}
		}
	}
	t.Fatalf("missing %q in %+v", label, r.keyboard)
	return ""
}

func TestMenuNavigation(t *testing.T) {
	b := load(t.TempDir(), nil)
	for _, cmd := range []string{"/start", "/menu"} {
		menu := b.command(1, cmd)
		add := b.callback(1, buttonData(t, menu, "➕ 添加订阅"))
		if !strings.Contains(add.text, "RSS") || len(b.feeds) != 0 {
			t.Fatalf("%s: expected a feed address prompt, got %q", cmd, add.text)
		}
		help := b.callback(1, buttonData(t, menu, "❓ 使用帮助"))
		if help.text != b.command(1, "/help").text {
			t.Fatalf("%s: help differs from /help", cmd)
		}
	}

	b.command(1, "https://example.org/1")
	for i := 2; i <= 6; i++ {
		b.command(1, fmt.Sprintf("/add https://example.org/%d", i))
	}
	first := b.callback(1, buttonData(t, b.command(1, "/menu"), "📋 我的订阅"))
	if !strings.Contains(first.text, "https://example.org/1") || strings.Contains(first.text, "https://example.org/6") {
		t.Fatalf("unexpected first page: %q", first.text)
	}
	for _, row := range first.keyboard {
		for _, btn := range row {
			if strings.Contains(btn.Text, "退订") {
				t.Fatalf("list view should not contain unsubscribe buttons, found %q", btn.Text)
			}
		}
	}
	second := b.callback(1, buttonData(t, first, "下一页 ▶"))
	for _, row := range second.keyboard {
		for _, btn := range row {
			if strings.Contains(btn.Text, "退订") {
				t.Fatalf("list page 2 should not contain unsubscribe buttons, found %q", btn.Text)
			}
		}
	}
	if second.text != b.command(1, "/list 2").text {
		t.Fatal("next page differs from /list 2")
	}
	if prev := b.callback(1, buttonData(t, second, "◀ 上一页")); prev.text != first.text {
		t.Fatalf("previous page did not restore page one: %q", prev.text)
	}

	rmFirst := b.callback(1, buttonData(t, b.command(1, "/menu"), "🗑️ 退订管理"))
	buttonData(t, rmFirst, "退订 #5")
	rmSecond := b.callback(1, buttonData(t, rmFirst, "下一页 ▶"))
	buttonData(t, rmSecond, "退订 #6")
	if prev := b.callback(1, buttonData(t, rmSecond, "◀ 上一页")); prev.text != rmFirst.text {
		t.Fatalf("previous unsubscribe page did not restore page one: %q", prev.text)
	}

	ask := b.callback(1, buttonData(t, rmSecond, "退订 #6"))
	if back := b.callback(1, buttonData(t, ask, "返回退订")); back.text != rmSecond.text {
		t.Fatal("back should keep the subscription and restore the current unsubscribe page")
	}
	ask = b.callback(1, buttonData(t, rmSecond, "退订 #6"))
	result := b.callback(1, buttonData(t, ask, "确认退订"))
	if !strings.Contains(result.text, "退订管理（1/1）") || len(b.feeds) != 5 {
		t.Fatalf("expected to return to the last remaining unsubscribe page, got %q", result.text)
	}
}

func TestConfirmUnsubscribe(t *testing.T) {
	dir := t.TempDir()
	b := load(dir, nil)
	const url = "https://example.org/private-feed"
	b.command(1, url)
	remove := buttonData(t, b.command(1, "/remove"), "退订 #1")
	confirm := buttonData(t, b.callback(1, remove), "确认退订")
	for _, data := range []string{remove, confirm} {
		if r := b.callback(2, data); strings.Contains(r.text, url) {
			t.Fatal("callback exposed another user's feed")
		}
	}
	if !strings.Contains(b.command(1, "/list").text, url) {
		t.Fatal("subscription removed without the owner's confirmation")
	}

	b.command(2, url)
	b.callback(2, confirm)
	b.callback(1, confirm)
	b = load(dir, nil)
	if strings.Contains(b.command(1, "/list").text, url) || !strings.Contains(b.command(2, "/list").text, url) {
		t.Fatal("expected only the confirming user to be removed after reload")
	}
}

func TestStaleUnsubscribeButton(t *testing.T) {
	dir := t.TempDir()
	b := load(dir, nil)
	b.command(1, "/add https://example.org/old")
	remove := buttonData(t, b.command(1, "/remove"), "退订 #1")
	confirm := buttonData(t, b.callback(1, remove), "确认退订")
	b.command(1, "/remove #1")
	if len(b.feeds) != 0 {
		t.Fatal("/remove #1 did not delete the feed")
	}

	// Restarting can assign the same ID to a different URL.
	b = load(dir, nil)
	b.command(1, "https://example.org/new")
	buttonData(t, b.command(1, "/remove"), "退订 #1")
	b.callback(1, confirm)
	if !strings.Contains(b.command(1, "/list").text, "https://example.org/new") {
		t.Fatal("old confirmation removed a new subscription")
	}
}
