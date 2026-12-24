package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	dir     string
	feeds   map[int]*feed
	lastID  int
	allowed map[int64]bool
	after   map[int64]time.Time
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

const help = `直接发送 RSS / Atom 地址即可订阅，也可以使用：
/add https://example.org/feed.xml
/list 查看我的订阅
/remove 编号 取消订阅

首次读取不推送历史文章，之后有新文章会通知你。`

func (b *bot) canUse(chat int64) bool { return len(b.allowed) == 0 || b.allowed[chat] }

func (b *bot) command(chat int64, text string) string {
	p := strings.Fields(text)
	if len(p) == 0 || len(p) > 2 {
		return help
	}
	cmd, _, _ := strings.Cut(strings.ToLower(p[0]), "@")
	arg := ""
	if len(p) == 2 {
		arg = p[1]
	} else if strings.HasPrefix(cmd, "http") {
		cmd, arg = "/add", p[0]
	}
	switch cmd {
	case "/add":
		raw := feedURL(arg)
		if raw == "" {
			return "请发送有效的公网 HTTP(S) 订阅地址，例如 /add https://example.org/feed.xml"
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
				return fmt.Sprintf("你已订阅 #%d。", target.ID)
			}
		}
		if count >= 50 {
			return "每人最多订阅 50 个地址，请先取消不需要的订阅。"
		}
		if total >= 1000 {
			return "机器人订阅数量已达上限。"
		}
		if target == nil {
			b.lastID++
			target = &feed{ID: b.lastID, URL: raw, Users: make(map[int64]int)}
			b.feeds[target.ID] = target
		}
		target.Users[chat] = target.Total
		b.save(target)
		return fmt.Sprintf("已添加订阅 #%d。只推送新文章，可用 /list 查看读取状态。", target.ID)
	case "/remove":
		id, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
		if err != nil || id < 1 {
			return "用法：/remove 编号（可用 /list 查看）"
		}
		if f := b.feeds[id]; f != nil {
			if _, ok := f.Users[chat]; ok {
				delete(f.Users, chat)
				delete(b.after, chat)
				b.save(f)
				return fmt.Sprintf("已取消订阅 #%d。", id)
			}
		}
		return "你的订阅中没有这个编号。"
	case "/list":
		var ids []int
		for id, f := range b.feeds {
			if _, ok := f.Users[chat]; ok {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return "还没有订阅。直接发送 RSS 或 Atom 地址即可添加。"
		}
		slices.Sort(ids)
		page := 1
		if arg != "" {
			page, _ = strconv.Atoi(arg)
		}
		pages := (len(ids) + 4) / 5
		if page < 1 || page > pages {
			return fmt.Sprintf("用法：/list 页码（1 至 %d）", pages)
		}
		var out strings.Builder
		fmt.Fprintf(&out, "我的订阅（%d/%d）", page, pages)
		for _, id := range ids[(page-1)*5 : min(page*5, len(ids))] {
			f := b.feeds[id]
			status := "检查中"
			if f.Failed {
				status = "读取失败，将重试"
			} else if f.Ready {
				status = "监控中"
			}
			fmt.Fprintf(&out, "\n\n#%d [%s] %s\n%s", id, status, f.Title, clean(f.URL, 180))
		}
		if page < pages {
			fmt.Fprintf(&out, "\n\n下一页：/list %d", page+1)
		}
		return out.String()
	}
	return help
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
