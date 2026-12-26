package main

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	errNoFeed      = errors.New("no RSS or Atom feed found")
	errFetchFailed = errors.New("failed to fetch URL")
)

type discoveredFeed struct {
	url      string
	snapshot snapshot
}

func inputURL(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "<")
	raw = strings.TrimSuffix(raw, ">")
	raw = strings.TrimRight(raw, "。，、；：！？）】》")
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n") {
		return ""
	}
	if strings.Contains(raw, "://") {
		return feedURL(raw)
	}
	if !looksLikeBareDomain(raw) {
		return ""
	}
	return feedURL("https://" + raw)
}

func looksLikeBareDomain(raw string) bool {
	if strings.HasPrefix(raw, "/") || strings.Contains(raw, "@") {
		return false
	}
	host := raw
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		port := host[i+1:]
		if port == "" {
			return false
		}
		for _, r := range port {
			if r < '0' || r > '9' {
				return false
			}
		}
		host = host[:i]
	}
	host = strings.TrimSuffix(host, ".")
	parts := strings.Split(host, ".")
	if len(parts) < 2 {
		return false
	}
	for _, label := range parts {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-') {
				return false
			}
		}
	}
	tld := strings.ToLower(parts[len(parts)-1])
	if len(tld) < 2 {
		return false
	}
	if strings.HasPrefix(tld, "xn--") {
		return len(tld) > 4
	}
	for _, r := range tld {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func discoverFeed(ctx context.Context, raw string) (discoveredFeed, error) {
	return discoverFeedWith(ctx, feedClient, raw, feedURL)
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if rem := l.max - l.buf.Len(); rem > 0 {
		n := min(len(p), rem)
		_, _ = l.buf.Write(p[:n])
	}
	return len(p), nil
}

func discoverFeedWith(ctx context.Context, client *http.Client, raw string, normalize func(string) string) (discoveredFeed, error) {
	raw = normalize(raw)
	if raw == "" {
		return discoveredFeed{}, errNoFeed
	}

	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return discoveredFeed{}, errFetchFailed
	}
	req.Header.Set("User-Agent", "rss2telegram/1.0")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml, text/html;q=0.9, */*;q=0.1")

	res, err := client.Do(req)
	if err != nil {
		return discoveredFeed{}, errFetchFailed
	}
	var (
		htmlSnippet []byte
		pageURL     *url.URL
		pageOK      bool
	)
	if res.Request != nil && res.Request.URL != nil {
		pageURL = res.Request.URL
	}
	if res.StatusCode == 200 {
		pageOK = true
		capture := &limitedBuffer{max: 512 << 10}
		limited := &io.LimitedReader{R: res.Body, N: 4<<20 + 1}
		s, parseErr := parse(io.TeeReader(limited, capture), pageURL)
		if parseErr == nil && limited.N > 0 {
			res.Body.Close()
			s.etag, s.modified = res.Header.Get("ETag"), res.Header.Get("Last-Modified")
			finalURL := raw
			if pageURL != nil {
				if u := normalize(pageURL.String()); u != "" {
					finalURL = u
				}
			}
			return discoveredFeed{url: finalURL, snapshot: s}, nil
		}
		// Read any remaining HTML up to 512 KiB so <head> and body links are captured.
		if capture.buf.Len() < capture.max && limited.N > 0 {
			_, _ = io.Copy(capture, io.LimitReader(limited, int64(capture.max-capture.buf.Len())))
		}
		htmlSnippet = capture.buf.Bytes()
	}
	res.Body.Close()

	if pageURL == nil {
		pageURL, _ = url.Parse(raw)
	}
	if pageURL == nil {
		return discoveredFeed{}, errFetchFailed
	}

	tried := map[string]bool{raw: true}
	if u := normalize(pageURL.String()); u != "" {
		tried[u] = true
	}

	var candidates []string
	addCandidate := func(u string) {
		if u == "" || tried[u] {
			return
		}
		tried[u] = true
		candidates = append(candidates, u)
	}
	if len(htmlSnippet) > 0 {
		for _, u := range extractFeedLinks(htmlSnippet, pageURL, normalize) {
			addCandidate(u)
		}
	}
	for _, u := range commonFeedPaths(pageURL, normalize) {
		addCandidate(u)
	}

	const maxProbes = 10
	probes := 0
	for _, cand := range candidates {
		if probes >= maxProbes || ctx.Err() != nil {
			break
		}
		probes++
		probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		s, finalURL, err := fetchWithClient(probeCtx, client, cand, "", "")
		cancel()
		if err != nil {
			continue
		}
		resolved := cand
		if finalURL != "" {
			if u := normalize(finalURL); u != "" {
				resolved = u
			}
		}
		return discoveredFeed{url: resolved, snapshot: s}, nil
	}
	if pageOK {
		return discoveredFeed{}, errNoFeed
	}
	return discoveredFeed{}, errFetchFailed
}

func extractFeedLinks(body []byte, base *url.URL, normalize func(string) string) []string {
	effectiveBase := base
	baseSet := false

	var primary, secondary, comments []string
	seen := make(map[string]bool)
	appendUnique := func(dst *[]string, rawHref string) {
		if len(*dst) >= 12 {
			return
		}
		href := strings.TrimSpace(html.UnescapeString(rawHref))
		if href == "" || strings.HasPrefix(href, "#") {
			return
		}
		low := strings.ToLower(href)
		if strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "mailto:") || strings.HasPrefix(low, "data:") {
			return
		}
		u, err := effectiveBase.Parse(href)
		if err != nil {
			return
		}
		norm := normalize(u.String())
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		*dst = append(*dst, norm)
	}

	n := len(body)
	for i := 0; i < n; {
		lt := bytes.IndexByte(body[i:], '<')
		if lt < 0 {
			break
		}
		i += lt
		if i+4 <= n && bytes.Equal(body[i:i+4], []byte("<!--")) {
			end := bytes.Index(body[i+4:], []byte("-->"))
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		if i+1 >= n {
			break
		}
		if body[i+1] == '/' || body[i+1] == '!' || body[i+1] == '?' {
			end := findTagEnd(body, i+1)
			if end < 0 {
				break
			}
			i = end + 1
			continue
		}

		nameStart := i + 1
		nameEnd := nameStart
		for nameEnd < n && isTagNameChar(body[nameEnd]) {
			nameEnd++
		}
		if nameEnd == nameStart {
			i++
			continue
		}
		tag := strings.ToLower(string(body[nameStart:nameEnd]))
		tagEnd := findTagEnd(body, nameEnd)
		if tagEnd < 0 {
			break
		}
		if tag == "script" || tag == "style" {
			i = skipRawElement(body, tagEnd+1, tag)
			continue
		}

		if tag == "base" || tag == "link" || tag == "a" {
			attrs := parseHTMLAttrs(body[nameEnd:tagEnd])
			switch tag {
			case "base":
				if !baseSet && attrs["href"] != "" {
					if u, err := base.Parse(strings.TrimSpace(html.UnescapeString(attrs["href"]))); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
						effectiveBase = u
						baseSet = true
					}
				}
			case "link":
				href := attrs["href"]
				if href == "" {
					break
				}
				rel := attrs["rel"]
				if !hasRelToken(rel, "alternate") && !hasRelToken(rel, "feed") {
					break
				}
				mime := baseMIME(attrs["type"])
				title := html.UnescapeString(attrs["title"])
				switch {
				case isFeedMIME(mime):
					if isCommentFeed(href, title) {
						appendUnique(&comments, href)
					} else {
						appendUnique(&primary, href)
					}
				case (mime == "application/xml" || mime == "text/xml") && (looksLikeFeedPath(href) || looksLikeFeedTitle(title)):
					if isCommentFeed(href, title) {
						appendUnique(&comments, href)
					} else {
						appendUnique(&secondary, href)
					}
				}
			case "a":
				href := attrs["href"]
				if href == "" {
					break
				}
				mime := baseMIME(attrs["type"])
				title := html.UnescapeString(attrs["title"])
				if isFeedMIME(mime) || looksLikeFeedPath(href) || (hasRelToken(attrs["rel"], "alternate") && looksLikeFeedTitle(title)) {
					if isCommentFeed(href, title) {
						appendUnique(&comments, href)
					} else {
						appendUnique(&secondary, href)
					}
				}
			}
		}
		i = tagEnd + 1
	}

	out := make([]string, 0, len(primary)+len(secondary)+len(comments))
	out = append(out, primary...)
	out = append(out, secondary...)
	out = append(out, comments...)
	return out
}

func isTagNameChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == ':'
}

func findTagEnd(body []byte, start int) int {
	var quote byte
	for i := start; i < len(body); i++ {
		c := body[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
		} else if c == '>' {
			return i
		}
	}
	return -1
}

func skipRawElement(body []byte, start int, tag string) int {
	needle := "</" + tag
	n := len(body)
	for i := start; i < n; {
		lt := bytes.IndexByte(body[i:], '<')
		if lt < 0 {
			return n
		}
		i += lt
		if i+len(needle) <= n && strings.EqualFold(string(body[i:i+len(needle)]), needle) {
			after := i + len(needle)
			if after >= n || body[after] == '>' || body[after] == ' ' || body[after] == '\t' || body[after] == '\r' || body[after] == '\n' {
				end := bytes.IndexByte(body[after:], '>')
				if end < 0 {
					return n
				}
				return after + end + 1
			}
		}
		i++
	}
	return n
}

func parseHTMLAttrs(s []byte) map[string]string {
	attrs := make(map[string]string, 4)
	n := len(s)
	for i := 0; i < n; {
		for i < n && (s[i] <= ' ' || s[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		kStart := i
		for i < n && s[i] > ' ' && s[i] != '=' && s[i] != '/' {
			i++
		}
		key := strings.ToLower(string(s[kStart:i]))
		for i < n && s[i] <= ' ' {
			i++
		}
		val := ""
		if i < n && s[i] == '=' {
			i++
			for i < n && s[i] <= ' ' {
				i++
			}
			if i < n && (s[i] == '"' || s[i] == '\'') {
				q := s[i]
				i++
				vStart := i
				for i < n && s[i] != q {
					i++
				}
				val = string(s[vStart:i])
				if i < n && s[i] == q {
					i++
				}
			} else {
				vStart := i
				for i < n && s[i] > ' ' {
					i++
				}
				val = string(s[vStart:i])
			}
		}
		if key != "" {
			if _, exists := attrs[key]; !exists {
				attrs[key] = val
			}
		}
	}
	return attrs
}

func hasRelToken(rel, target string) bool {
	for _, tok := range strings.Fields(strings.ToLower(rel)) {
		if tok == target {
			return true
		}
	}
	return false
}

func baseMIME(typ string) string {
	typ, _, _ = strings.Cut(typ, ";")
	return strings.ToLower(strings.TrimSpace(typ))
}

func isFeedMIME(mime string) bool {
	switch mime {
	case "application/rss+xml", "application/atom+xml", "application/rdf+xml",
		"text/rss+xml", "text/atom+xml", "application/rss", "application/atom":
		return true
	}
	return false
}

func isCommentFeed(href, title string) bool {
	lowHref := strings.ToLower(href)
	lowTitle := strings.ToLower(title)
	return strings.Contains(lowHref, "/comments") ||
		strings.Contains(lowHref, "comments-rss") ||
		strings.Contains(lowHref, "comment-feed") ||
		strings.Contains(lowHref, "comments.xml") ||
		strings.Contains(lowTitle, "comments feed") ||
		strings.Contains(lowTitle, "评论")
}

func looksLikeFeedTitle(title string) bool {
	low := strings.ToLower(title)
	return strings.Contains(low, "rss") || strings.Contains(low, "atom") || strings.Contains(low, "feed") || strings.Contains(title, "订阅")
}

func looksLikeFeedPath(rawHref string) bool {
	u, err := url.Parse(strings.TrimSpace(rawHref))
	if err != nil {
		return false
	}
	p := strings.ToLower(u.Path)
	q := strings.ToLower(u.RawQuery)
	for _, bad := range []string{"sitemap", "opensearch", "osd.xml", "rsd.xml", "wlwmanifest"} {
		if strings.Contains(p, bad) {
			return false
		}
	}
	for _, suf := range []string{
		".rss", ".atom", "/rss", "/rss/", "/rss.xml", "/rss2.xml",
		"/atom", "/atom/", "/atom.xml", "/feed", "/feed/", "/feed.xml",
		"/index.xml", "/feeds/posts/default",
	} {
		if strings.HasSuffix(p, suf) || p == strings.TrimPrefix(suf, "/") {
			return true
		}
	}
	if strings.Contains(p, "/rss/") || strings.Contains(p, "/atom/") || strings.Contains(p, "/feed/") {
		return true
	}
	return strings.Contains(q, "feed=") || strings.Contains(q, "format=rss") || strings.Contains(q, "format=atom")
}

func commonFeedPaths(base *url.URL, normalize func(string) string) []string {
	var paths []string
	seen := make(map[string]bool)
	add := func(ref string) {
		u, err := base.Parse(ref)
		if err != nil {
			return
		}
		if norm := normalize(u.String()); norm != "" && !seen[norm] {
			seen[norm] = true
			paths = append(paths, norm)
		}
	}

	subSuffixes := []string{"feed", "rss.xml", "atom.xml", "feed.xml", "index.xml"}
	rootPaths := []string{"/feed", "/rss.xml", "/atom.xml", "/feed.xml", "/index.xml", "/rss", "/rss2.xml", "/feeds/posts/default"}

	p := base.Path
	var subDir string
	if p != "" && p != "/" {
		dir := p
		if !strings.HasSuffix(dir, "/") {
			last := dir[strings.LastIndex(dir, "/")+1:]
			if !strings.Contains(last, ".") {
				dir += "/"
			} else {
				dir = dir[:strings.LastIndex(dir, "/")+1]
			}
		}
		// Only prioritize subpath candidates for shallow paths like /blog/.
		if dir != "/" && strings.Count(strings.Trim(dir, "/"), "/") == 0 {
			subDir = dir
		}
	}

	if subDir != "" {
		for _, suf := range subSuffixes {
			add(subDir + suf)
		}
	}
	for _, rp := range rootPaths {
		add(rp)
	}
	return paths
}
