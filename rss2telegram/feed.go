package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func feedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	host := strings.TrimSuffix(u.Hostname(), ".")
	if ip, err := netip.ParseAddr(host); host == "localhost" || err == nil && !publicIP(ip) {
		return ""
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
	}
	if u.Scheme == "https" && u.Port() == "443" || u.Scheme == "http" && u.Port() == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	if u.Path == "" {
		u.Path = "/"
	}
	u.Fragment = ""
	return u.String()
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	for _, block := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001::/23", "2001:db8::/32", "2002::/16"} {
		if netip.MustParsePrefix(block).Contains(ip) {
			return false
		}
	}
	return ip.Is4() || netip.MustParsePrefix("2000::/3").Contains(ip)
}

var feedClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		// Check the actual socket address after DNS resolution, including redirects.
		DialContext: (&net.Dialer{Control: func(_, addr string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(addr)
			if err != nil || !publicIP(ap.Addr()) {
				return errors.New("non-public address")
			}
			return nil
		}}).DialContext,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 4 || feedURL(req.URL.String()) == "" {
			return errors.New("invalid redirect")
		}
		req.Header.Del("Referer")
		return nil
	},
}

type article struct{ key, title, link string }
type snapshot struct {
	title, etag, modified string
	articles              []article
	unchanged             bool
}

func fetch(raw, etag, modified string) (snapshot, error) {
	s, _, err := fetchWithClient(context.Background(), feedClient, raw, etag, modified)
	return s, err
}

func fetchWithClient(ctx context.Context, client *http.Client, raw, etag, modified string) (snapshot, string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return snapshot{}, "", err
	}
	req.Header.Set("User-Agent", "rss2telegram/1.0")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.1")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}
	res, err := client.Do(req)
	if err != nil {
		return snapshot{}, "", err
	}
	defer res.Body.Close()
	if res.StatusCode == 304 && (etag != "" || modified != "") {
		return snapshot{unchanged: true}, "", nil
	}
	if res.StatusCode != 200 {
		return snapshot{}, "", errors.New("feed HTTP error")
	}
	data := &io.LimitedReader{R: res.Body, N: 4<<20 + 1}
	s, err := parse(data, res.Request.URL)
	if data.N == 0 {
		return snapshot{}, "", errors.New("feed too large")
	}
	s.etag, s.modified = res.Header.Get("ETag"), res.Header.Get("Last-Modified")
	finalURL := raw
	if res.Request != nil && res.Request.URL != nil {
		finalURL = res.Request.URL.String()
	}
	return s, finalURL, err
}

var tags = regexp.MustCompile(`<[^>]*>`)

func clean(s string, limit int) string {
	s = s[:min(len(s), 4096)]
	s = html.UnescapeString(tags.ReplaceAllString(s, " "))
	chars := []rune(strings.Join(strings.Fields(s), " "))
	if len(chars) > limit {
		return string(chars[:limit]) + "…"
	}
	return string(chars)
}

func readArticle(d *xml.Decoder, el *xml.StartElement, base *url.URL) (article, error) {
	var item struct {
		Title       string `xml:"title"`
		GUID        string `xml:"guid"`
		ID          string `xml:"id"`
		Date        string `xml:"pubDate"`
		Updated     string `xml:"updated"`
		Description string `xml:"description"`
		Links       []struct {
			Text string `xml:",chardata"`
			Href string `xml:"href,attr"`
			Rel  string `xml:"rel,attr"`
		} `xml:"link"`
	}
	if err := d.DecodeElement(&item, el); err != nil {
		return article{}, err
	}
	a := article{title: clean(cmp.Or(item.Title, item.Description), 200)}
	if a.title == "" {
		a.title = "无标题"
	}
	for _, l := range item.Links {
		if l.Rel != "" && l.Rel != "alternate" {
			continue
		}
		raw := strings.TrimSpace(cmp.Or(l.Href, l.Text))
		if raw == "" || len(raw) > 2048 {
			continue
		}
		if u, err := base.Parse(raw); err == nil && feedURL(u.String()) != "" {
			a.link = u.String()
			break
		}
	}
	id := cmp.Or(strings.TrimSpace(item.GUID), strings.TrimSpace(item.ID), a.link)
	if id == "" {
		id = strings.Join([]string{item.Title, item.Date, item.Updated, item.Description}, "\n")
	}
	hash := sha256.Sum256([]byte(id))
	a.key = hex.EncodeToString(hash[:12])
	return a, nil
}

func parse(r io.Reader, base *url.URL) (snapshot, error) {
	br := bufio.NewReader(r)
	if bom, err := br.Peek(3); err == nil && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = br.Discard(3)
	}
	d := xml.NewDecoder(br)
	var s snapshot
	var root string
	var channel, valid bool
	depth := 0
	for {
		t, err := d.Token()
		if err == io.EOF && valid && depth == 0 {
			return s, nil
		}
		if err != nil || depth > 64 {
			return snapshot{}, errors.New("invalid RSS or Atom")
		}
		switch el := t.(type) {
		case xml.StartElement:
			name := el.Name.Local
			switch {
			case depth == 0:
				if root != "" || (name != "rss" && name != "RDF" && name != "feed") {
					return snapshot{}, errors.New("not a feed")
				}
				root, valid = name, name == "feed"
			case depth == 1 && name == "channel" && root != "feed":
				channel, valid = true, true
			case name == "title" && (depth == 2 && channel || depth == 1 && root == "feed"):
				if err := d.DecodeElement(&s.title, &el); err != nil {
					return snapshot{}, err
				}
				s.title = clean(s.title, 90)
				continue
			case (name == "entry" && depth == 1 && root == "feed") ||
				(name == "item" && (depth == 2 && channel || depth == 1 && root == "RDF")):
				if len(s.articles) >= 256 {
					if err := d.Skip(); err != nil {
						return snapshot{}, err
					}
					continue
				}
				a, err := readArticle(d, &el, base)
				if err != nil {
					return snapshot{}, err
				}
				s.articles = append(s.articles, a)
				continue
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 1 {
				channel = false
			}
		}
	}
}
