package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type feed struct {
	ID                         int
	URL, Title, ETag, Modified string
	Ready, Failed              bool
	Seen                       []string
	// Each subscriber has a cursor in the same sequence of notification batches.
	Users    map[int64]int
	Total    int
	Pending  []string
	due      time.Time
	checking bool
	failures int
}

type bot struct {
	dir      string
	feeds    map[int]*feed
	lastID   int
	allowed  map[int64]bool
	after    map[int64]time.Time
	discover func(context.Context, string) (discoveredFeed, error)
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func load(dir string, allowed map[int64]bool) *bot {
	must(os.MkdirAll(dir, 0700))
	b := &bot{dir: dir, feeds: make(map[int]*feed), allowed: allowed, after: make(map[int64]time.Time)}
	paths, err := filepath.Glob(filepath.Join(dir, "feed-*.json"))
	must(err)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		must(err)
		var f feed
		must(json.Unmarshal(data, &f))
		b.feeds[f.ID] = &f
		b.lastID = max(b.lastID, f.ID)
	}
	return b
}

func (b *bot) save(f *feed) {
	path := filepath.Join(b.dir, fmt.Sprintf("feed-%d.json", f.ID))
	if len(f.Users) == 0 {
		delete(b.feeds, f.ID)
		must(os.Remove(path))
		return
	}
	keep := 0
	for chat, cursor := range f.Users {
		if cursor < f.Total-64 {
			cursor = f.Total - 64
			f.Users[chat] = cursor
		}
		keep = max(keep, f.Total-cursor)
	}
	if keep < len(f.Pending) {
		f.Pending = slices.Delete(f.Pending, 0, len(f.Pending)-keep)
	}
	data, err := json.Marshal(f)
	must(err)
	tmp := path + ".tmp"
	must(os.WriteFile(tmp, data, 0600))
	must(os.Rename(tmp, path))
}

func (b *bot) canUse(chat int64) bool { return len(b.allowed) == 0 || b.allowed[chat] }

func (b *bot) canUseGroup(chat, user int64) bool {
	if len(b.allowed) == 0 || b.allowed[chat] {
		return true
	}
	return user > 0 && b.allowed[user]
}

func (b *bot) canDeliver(chat int64) bool {
	if len(b.allowed) == 0 || b.allowed[chat] {
		return true
	}
	if chat < 0 {
		for id := range b.allowed {
			if id < 0 {
				return false
			}
		}
		return true
	}
	return false
}

func (b *bot) migrateChat(oldChat, newChat int64) {
	if oldChat == 0 || newChat == 0 || oldChat == newChat {
		return
	}
	if t, ok := b.after[oldChat]; ok {
		b.after[newChat] = t
		delete(b.after, oldChat)
	}
	for _, f := range b.feeds {
		cursor, ok := f.Users[oldChat]
		if !ok {
			continue
		}
		delete(f.Users, oldChat)
		if existing, exists := f.Users[newChat]; !exists || cursor > existing {
			f.Users[newChat] = cursor
		}
		b.save(f)
	}
}

func (b *bot) checkAdd(chat int64, raw string) (*feed, string) {
	if raw == "" {
		return nil, "请发送有效的公网网站地址或 RSS / Atom 链接，例如 https://example.org 或 https://example.org/feed.xml"
	}
	var target *feed
	count, total := 0, 0
	for _, f := range b.feeds {
		total += len(f.Users)
		if _, ok := f.Users[chat]; ok {
			count++
		}
		if f.URL == raw {
			target = f
		}
	}
	if target != nil {
		if _, ok := target.Users[chat]; ok {
			if target.Title != "" {
				return target, fmt.Sprintf("你已订阅 #%d（%s）。\n%s", target.ID, target.Title, clean(target.URL, 180))
			}
			return target, fmt.Sprintf("你已订阅 #%d。", target.ID)
		}
	}
	if count >= 50 {
		return nil, "每人最多订阅 50 个地址，请先取消不需要的订阅。"
	}
	if total >= 1000 {
		return nil, "机器人订阅数量已达上限。"
	}
	return target, ""
}

func (b *bot) add(chat int64, arg string) string {
	raw := inputURL(arg)
	target, errMsg := b.checkAdd(chat, raw)
	if errMsg != "" {
		return errMsg
	}
	if target == nil {
		b.lastID++
		target = &feed{ID: b.lastID, URL: raw, Users: make(map[int64]int)}
		b.feeds[target.ID] = target
	}
	target.Users[chat] = target.Total
	b.save(target)
	return fmt.Sprintf("已添加订阅 #%d。只推送新文章，可用 /list 查看读取状态。", target.ID)
}

func (b *bot) finishDiscovery(d discovery, interval time.Duration) reply {
	if d.err != nil {
		if errors.Is(d.err, errNoFeed) {
			return menu("未在该网址自动识别到 RSS 或 Atom 订阅地址。\n\n请确认网站提供订阅源，或直接发送完整的 RSS / Atom 地址。")
		}
		return menu("未能读取该地址，请确认网址可从公网访问，或稍后重试。")
	}
	resolved := d.result.url
	target, errMsg := b.checkAdd(d.chat, resolved)
	if errMsg != "" {
		return menu(errMsg)
	}
	if target == nil {
		b.lastID++
		target = &feed{ID: b.lastID, URL: resolved, Users: make(map[int64]int)}
		b.feeds[target.ID] = target
	}
	if !target.Ready {
		target.apply(d.result.snapshot)
		target.due = time.Now().Add(interval)
	}
	target.Users[d.chat] = target.Total
	b.save(target)

	var out strings.Builder
	if resolved != d.inputURL {
		fmt.Fprintf(&out, "已自动识别并添加订阅 #%d。", target.ID)
	} else {
		fmt.Fprintf(&out, "已添加订阅 #%d。", target.ID)
	}
	if target.Title != "" {
		fmt.Fprintf(&out, "\n标题：%s", target.Title)
	}
	fmt.Fprintf(&out, "\n地址：%s\n\n首次读取已跳过历史文章，之后有新文章会通知你。", clean(target.URL, 180))
	return menu(out.String())
}

func (b *bot) remove(chat int64, id int) string {
	if f := b.feeds[id]; f != nil {
		if _, ok := f.Users[chat]; ok {
			delete(f.Users, chat)
			delete(b.after, chat)
			b.save(f)
			return fmt.Sprintf("已取消订阅 #%d。", id)
		}
	}
	return "你的订阅中没有这个编号。"
}

func (f *feed) apply(s snapshot) bool {
	changed := f.Failed
	f.Failed = false
	if s.unchanged {
		return changed
	}
	if !f.Ready || f.Title != s.title || f.ETag != s.etag || f.Modified != s.modified {
		changed = true
	}
	f.Title, f.ETag, f.Modified = s.title, s.etag, s.modified
	name := f.Title
	if name == "" {
		u, _ := url.Parse(f.URL)
		name = clean(u.Hostname(), 90)
	}
	seen := make(map[string]bool, len(f.Seen))
	for _, key := range f.Seen {
		seen[key] = true
	}
	var batch strings.Builder
	flush := func() {
		if batch.Len() > 0 {
			f.Pending = append(f.Pending, batch.String())
			f.Total++
			batch.Reset()
		}
	}
	for i := len(s.articles) - 1; i >= 0; i-- {
		a := s.articles[i]
		if seen[a.key] {
			continue
		}
		seen[a.key], changed = true, true
		f.Seen = append(f.Seen, a.key)
		if !f.Ready {
			continue
		}
		line := "\n\n" + a.title
		if a.link != "" {
			line += "\n" + a.link
		}
		if batch.Len()+len(line) > 3800 {
			flush()
		}
		if batch.Len() == 0 {
			fmt.Fprintf(&batch, "【%s】", name)
		}
		batch.WriteString(line)
	}
	flush()
	f.Ready = true
	if excess := len(f.Seen) - 512; excess > 0 {
		// Never evict a pinned article that is still in the current feed.
		for _, a := range s.articles {
			delete(seen, a.key)
		}
		f.Seen = slices.DeleteFunc(f.Seen, func(key string) bool {
			if excess == 0 || !seen[key] {
				return false
			}
			excess--
			return true
		})
	}
	return changed
}
