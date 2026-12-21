// Package cloud supports 115 Web sessions and 115 Open Platform authorization.
package cloud

import (
	"context"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const userAgent = "115-Web/1.0"

var (
	errResponse = errors.New("115 返回的数据格式异常")
	errAuth     = errors.New("115 授权失效，请重新绑定")
)

type Client struct {
	http                    *http.Client
	passport, status, files string
	clientID                string
	path                    string
	aead                    cipher.AEAD
	// Only one operation can consume or replace a single-use refresh token.
	gate     chan struct{}
	bound    atomic.Bool
	login    *device
	webLogin *webSession
	creds    credentials
}

func New(configDir, clientID string) (*Client, error) {
	c := &Client{
		http:     &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		passport: "https://passportapi.115.com/open/",
		status:   "https://qrcodeapi.115.com/get/status/",
		files:    "https://proapi.115.com/open/ufile/",
		clientID: strings.TrimSpace(clientID), gate: make(chan struct{}, 1),
	}
	if err := c.load(configDir); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) Bound() bool { return c.bound.Load() }

func (c *Client) lock(ctx context.Context) error {
	select {
	case c.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *Client) unlock() { <-c.gate }

type response struct {
	State json.RawMessage `json:"state"`
	Code  json.Number     `json:"code"`
	Errno json.Number     `json:"errno"`
	Error json.RawMessage `json:"error"`
	Count json.Number     `json:"count"`
	Data  json.RawMessage `json:"data"`
}

func (c *Client) request(ctx context.Context, method, endpoint string, args url.Values, token string) (response, error) {
	var out response
	var body io.Reader
	if method == http.MethodGet {
		endpoint += "?" + args.Encode()
	} else {
		body = strings.NewReader(args.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return out, errors.New("无法构造 115 请求")
	}
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		// url.Error includes the signed poll URL. Never forward it or the response body.
		if errors.Is(err, context.DeadlineExceeded) {
			return out, context.DeadlineExceeded
		}
		return out, errors.New("115 网络请求失败")
	}
	defer res.Body.Close()
	if res.StatusCode == 401 {
		return out, errAuth
	}
	if res.StatusCode != 200 {
		return out, fmt.Errorf("115 请求失败（HTTP %d）", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if err != nil || len(raw) > 8<<20 || json.Unmarshal(raw, &out) != nil {
		return out, errResponse
	}
	code := out.Code.String()
	if code == "" || code == "0" {
		code = out.Errno.String()
	}
	if code == "99" || strings.HasPrefix(code, "401") {
		return out, errAuth
	}
	if code != "" && code != "0" {
		n, err := strconv.ParseInt(code, 10, 32)
		if err != nil {
			return out, errResponse
		}
		return out, fmt.Errorf("115 请求被拒绝（错误码 %d）", n)
	}
	switch string(out.Error) {
	case "", `""`, "null", "0", "false":
	default:
		return out, errResponse
	}
	if string(out.State) == "false" || string(out.State) == "0" || len(out.Data) == 0 || string(out.Data) == "null" {
		return out, errResponse
	}
	return out, nil
}

func (c *Client) fileRequest(ctx context.Context, method, path string, args url.Values) (response, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if !c.Bound() {
		return response{}, errors.New("请先绑定 115 账号")
	}
	if time.Now().After(c.creds.Expires) {
		if err := c.refresh(ctx, c.creds.Refresh); err != nil {
			return response{}, err
		}
	}
	resp, err := c.request(ctx, method, c.files+path, args, c.creds.Access)
	if !errors.Is(err, errAuth) {
		return resp, err
	}
	if err := c.refresh(ctx, c.creds.Refresh); err != nil {
		return response{}, err
	}
	return c.request(ctx, method, c.files+path, args, c.creds.Access)
}

type Entry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Dir      bool   `json:"dir"`
	Size     int64  `json:"size"`
	PickCode string `json:"pickCode"`
	SHA1     string `json:"sha1"`
}

func (c *Client) List(ctx context.Context, folderID string, offset, limit int) ([]Entry, int, error) {
	if err := c.lock(ctx); err != nil {
		return nil, 0, err
	}
	defer c.unlock()
	if folderID == "" {
		folderID = "0"
	}
	if _, err := strconv.ParseUint(folderID, 10, 64); err != nil || offset < 0 || limit <= 0 || limit > 1150 {
		return nil, 0, errors.New("目录 ID 或分页参数无效")
	}
	if c.creds.Web != nil {
		return c.webList(ctx, folderID, offset, limit)
	}
	res, err := c.fileRequest(ctx, http.MethodGet, "files", url.Values{
		"cid": {folderID}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(limit)},
		"show_dir": {"1"}, "cur": {"1"}, "asc": {"1"}, "o": {"file_name"}, "custom_order": {"1"},
	})
	if err != nil {
		return nil, 0, err
	}
	var rows []struct {
		Fid, Fc, Fs  json.Number
		Fn, Pc, Sha1 string
	}
	total, err := strconv.Atoi(res.Count.String())
	if err != nil || total < 0 || json.Unmarshal(res.Data, &rows) != nil {
		return nil, 0, errResponse
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		if r.Fid == "" || r.Fn == "" || (r.Fc != "0" && r.Fc != "1") {
			return nil, 0, errResponse
		}
		size, err := r.Fs.Int64()
		if r.Fc == "1" && (err != nil || size < 0) {
			return nil, 0, errResponse
		}
		entries = append(entries, Entry{ID: r.Fid.String(), Name: r.Fn, Dir: r.Fc == "0", Size: size, PickCode: r.Pc, SHA1: r.Sha1})
	}
	return entries, total, nil
}

func (c *Client) Download(ctx context.Context, pickCode string) (string, http.Header, error) {
	if pickCode == "" || len(pickCode) > 128 || strings.ContainsAny(pickCode, ",\r\n ") {
		return "", nil, errors.New("无效的文件提取码")
	}
	if err := c.lock(ctx); err != nil {
		return "", nil, err
	}
	defer c.unlock()
	if c.creds.Web != nil {
		return c.webDownload(ctx, pickCode)
	}
	res, err := c.fileRequest(ctx, http.MethodPost, "downurl", url.Values{"pick_code": {pickCode}})
	if err != nil {
		return "", nil, err
	}
	var links map[string]struct {
		PickCode string `json:"pick_code"`
		URL      struct {
			URL string `json:"url"`
		} `json:"url"`
	}
	if json.Unmarshal(res.Data, &links) != nil || len(links) != 1 {
		return "", nil, errors.New("115 未返回可用下载链接")
	}
	for _, link := range links {
		u, err := url.Parse(link.URL.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || (link.PickCode != "" && link.PickCode != pickCode) {
			return "", nil, errResponse
		}
		return link.URL.URL, http.Header{"User-Agent": {userAgent}}, nil
	}
	return "", nil, errResponse
}
