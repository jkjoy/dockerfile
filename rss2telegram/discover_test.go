package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const sampleRSS = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
<title>Example Blog</title>
<item><title>Hello World</title><link>https://example.org/hello</link><guid>hello-1</guid></item>
</channel></rss>`

const sampleAtom = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
<title>Atom Feed</title>
<entry><title>First Post</title><id>post-1</id><link href="https://example.org/p1"/></entry>
</feed>`

func testNormalizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	if u.Path == "" {
		u.Path = "/"
	}
	u.Fragment = ""
	return u.String()
}

func TestInputURLAndParseCommand(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://example.org/feed.xml", "https://example.org/feed.xml"},
		{"http://example.org", "http://example.org/"},
		{"example.org", "https://example.org/"},
		{"blog.example.org/posts", "https://blog.example.org/posts"},
		{"<https://example.org/blog>", "https://example.org/blog"},
		{"https://example.org。", "https://example.org/"},
		{"localhost", ""},
		{"127.0.0.1", ""},
		{"192.168.1.1", ""},
		{"ftp://example.org/feed.xml", ""},
		{"1.2", ""},
		{"hello", ""},
		{"user@example.org", ""},
	}
	for _, tc := range cases {
		if got := inputURL(tc.in); got != tc.want {
			t.Errorf("inputURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	cmd, arg := parseCommand("阮一峰的网络日志\nhttps://www.ruanyifeng.com/blog/")
	if cmd != "/add" || arg != "https://www.ruanyifeng.com/blog/" {
		t.Fatalf("expected share text to extract URL, got cmd=%q arg=%q", cmd, arg)
	}
	cmd, arg = parseCommand("jiong.us")
	if cmd != "/add" || arg != "jiong.us" {
		t.Fatalf("expected bare domain to parse as /add, got cmd=%q arg=%q", cmd, arg)
	}
	cmd, _ = parseCommand("compare https://a.example.org and https://b.example.org")
	if cmd != "" {
		t.Fatalf("expected multiple URLs in text to be ignored, got cmd=%q", cmd)
	}
}

func TestExtractFeedLinks(t *testing.T) {
	base, _ := url.Parse("https://example.org/blog/post-1")
	doc := []byte(`<!doctype html>
<html>
<head>
  <!-- <link rel="alternate" type="application/rss+xml" href="/commented-out.xml"> -->
  <script>var x = '<link rel="alternate" type="application/rss+xml" href="/in-script.xml">';</script>
  <style>/* <link rel="alternate" type="application/rss+xml" href="/in-style.xml"> */</style>
  <base href="https://example.org/blog/">
  <link rel="alternate" type="application/rss+xml" title="Blog &raquo; Comments Feed" href="/comments/feed/">
  <link rel='alternate' type='application/atom+xml; charset=utf-8' title='Main Atom' href='atom.xml?lang=zh&amp;v=1'>
  <link rel=alternate type=application/rss+xml href="http://127.0.0.1/ssrf.xml">
  <link rel="alternate" type="application/feed+json" href="/feed.json">
  <link rel="alternate" type="application/xml" title="Sitemap" href="/sitemap.xml">
</head>
<body>
  <a href="/rss.xml">RSS</a>
</body>
</html>`)

	links := extractFeedLinks(doc, base, feedURL)
	want := []string{
		"https://example.org/blog/atom.xml?lang=zh&v=1",
		"https://example.org/rss.xml",
		"https://example.org/comments/feed/",
	}
	if len(links) != len(want) {
		t.Fatalf("got links %v, want %v", links, want)
	}
	for i := range want {
		if links[i] != want[i] {
			t.Fatalf("links[%d] = %q, want %q (all: %v)", i, links[i], want[i], links)
		}
	}
}

func TestDiscoverFeedHTMLAndFallback(t *testing.T) {
	t.Run("direct feed with BOM", func(t *testing.T) {
		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("ETag", `"v1"`)
			fmt.Fprint(w, "\xEF\xBB\xBF"+sampleRSS)
		}))
		defer srv.Close()

		got, err := discoverFeedWith(context.Background(), srv.Client(), srv.URL+"/rss.xml", testNormalizeURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hits != 1 {
			t.Fatalf("expected single request for direct feed, got %d", hits)
		}
		if got.url != srv.URL+"/rss.xml" || got.snapshot.title != "Example Blog" || got.snapshot.etag != `"v1"` {
			t.Fatalf("unexpected direct feed result: %+v", got)
		}
	})

	t.Run("HTML link alternate prefers main over comments", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprint(w, `<html><head>
					<link rel="alternate" type="application/rss+xml" title="Site Comments Feed" href="/comments/feed/">
					<link rel="alternate" type="application/atom+xml" title="Site Feed" href="/custom/atom.xml">
				</head><body>hello</body></html>`)
			case "/custom/atom.xml":
				fmt.Fprint(w, sampleAtom)
			case "/comments/feed/":
				fmt.Fprint(w, sampleRSS)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got, err := discoverFeedWith(context.Background(), srv.Client(), srv.URL, testNormalizeURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.url != srv.URL+"/custom/atom.xml" || got.snapshot.title != "Atom Feed" {
			t.Fatalf("expected main Atom feed, got %+v", got)
		}
	})

	t.Run("broken link falls back to common path", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/blog":
				http.Redirect(w, r, "/blog/", http.StatusMovedPermanently)
			case "/blog/":
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/broken.xml"></head></html>`)
			case "/blog/atom.xml":
				fmt.Fprint(w, sampleAtom)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got, err := discoverFeedWith(context.Background(), srv.Client(), srv.URL+"/blog", testNormalizeURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.url != srv.URL+"/blog/atom.xml" || got.snapshot.title != "Atom Feed" {
			t.Fatalf("expected /blog/atom.xml fallback, got %+v", got)
		}
	})

	t.Run("HTML page without any feed returns errNoFeed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, `<html><head><title>Plain Site</title></head><body>No feed here</body></html>`)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		_, err := discoverFeedWith(context.Background(), srv.Client(), srv.URL, testNormalizeURL)
		if !errors.Is(err, errNoFeed) {
			t.Fatalf("expected errNoFeed, got %v", err)
		}
	})

	t.Run("production feedClient rejects loopback SSRF", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, sampleRSS)
		}))
		defer srv.Close()

		if _, err := discoverFeed(context.Background(), srv.URL); err == nil {
			t.Fatal("expected production discoverFeed to reject loopback URL")
		}
	})
}

func TestFinishDiscoveryAndDeduplication(t *testing.T) {
	b := load(t.TempDir(), nil)
	snap := snapshot{
		title:    "Example Blog",
		articles: []article{{key: "a1", title: "Old Post", link: "https://example.org/old"}},
	}

	out := b.finishDiscovery(discovery{
		chat:     1,
		inputURL: "https://example.org/",
		result:   discoveredFeed{url: "https://example.org/feed.xml", snapshot: snap},
	}, 5*time.Minute)
	if !strings.Contains(out.text, "已自动识别并添加订阅 #1") || !strings.Contains(out.text, "Example Blog") || !strings.Contains(out.text, "https://example.org/feed.xml") {
		t.Fatalf("unexpected discovery reply: %q", out.text)
	}
	f := b.feeds[1]
	if f == nil || !f.Ready || f.URL != "https://example.org/feed.xml" || len(f.Seen) != 1 || len(f.Pending) != 0 {
		t.Fatalf("expected feed to be initialized and ready without pending history: %+v", f)
	}

	// Same user sending homepage again should report already subscribed.
	dup := b.finishDiscovery(discovery{
		chat:     1,
		inputURL: "https://example.org/",
		result:   discoveredFeed{url: "https://example.org/feed.xml", snapshot: snap},
	}, 5*time.Minute)
	if !strings.Contains(dup.text, "你已订阅 #1") || len(b.feeds) != 1 {
		t.Fatalf("expected duplicate subscription notice, got %q (feeds=%d)", dup.text, len(b.feeds))
	}

	// Another user sending homepage should reuse feed #1.
	u2 := b.finishDiscovery(discovery{
		chat:     2,
		inputURL: "https://example.org/",
		result:   discoveredFeed{url: "https://example.org/feed.xml", snapshot: snap},
	}, 5*time.Minute)
	if !strings.Contains(u2.text, "#1") || len(b.feeds) != 1 || len(b.feeds[1].Users) != 2 {
		t.Fatalf("expected second user to share feed #1, got %q (feeds=%d)", u2.text, len(b.feeds))
	}

	// Failed discovery should not create a broken feed.
	fail := b.finishDiscovery(discovery{
		chat:     1,
		inputURL: "https://nofeed.example.org/",
		err:      errNoFeed,
	}, 5*time.Minute)
	if !strings.Contains(fail.text, "未在该网址自动识别到") || len(b.feeds) != 1 {
		t.Fatalf("unexpected failure reply: %q (feeds=%d)", fail.text, len(b.feeds))
	}

	// addRequest should skip already-ready feeds and invalid URLs, but accept new sites.
	mkUpdate := func(chat int64, text string) update {
		var u update
		u.Message.Chat.ID = chat
		u.Message.Chat.Type = "private"
		u.Message.Text = text
		return u
	}
	if _, _, ok := b.addRequest(mkUpdate(3, "https://example.org/feed.xml")); ok {
		t.Fatal("expected already-ready feed URL to skip discovery")
	}
	if _, _, ok := b.addRequest(mkUpdate(1, "http://127.0.0.1/feed.xml")); ok {
		t.Fatal("expected loopback URL to skip discovery")
	}
	if chat, raw, ok := b.addRequest(mkUpdate(1, "newsite.example.org")); !ok || chat != 1 || raw != "https://newsite.example.org/" {
		t.Fatalf("expected bare domain to trigger discovery, got chat=%d raw=%q ok=%v", chat, raw, ok)
	}
}
