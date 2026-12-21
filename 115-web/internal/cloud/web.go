package cloud

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"

	"github.com/SheltonZhu/115driver/pkg/driver"
)

type webCredential = driver.Credential

func (v credentials) valid() bool {
	if v.Web != nil {
		return v.Web.UID != "" && v.Web.CID != "" && v.Web.SEID != "" && v.Access == "" && v.Refresh == ""
	}
	return v.Access != "" && v.Refresh != ""
}

type webSession struct {
	qr      *driver.QRCodeSession
	expires time.Time
}

// The SDK does not take a context on its QR and download methods.
type scopedTransport struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t scopedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || !strings.HasSuffix(r.URL.Hostname(), ".115.com") {
		return nil, errors.New("不支持的 115 请求地址")
	}
	return t.base.RoundTrip(r.WithContext(t.ctx))
}

func (c *Client) sdk(parent context.Context) (*driver.Pan115Client, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	base := c.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	jar, _ := cookiejar.New(nil)
	h := &http.Client{Transport: scopedTransport{ctx, base}, Jar: jar, CheckRedirect: c.http.CheckRedirect}
	d := driver.New(driver.WithClient(h)).SetUserAgent(userAgent)
	if c.creds.Web != nil {
		d.ImportCredential(c.creds.Web)
	}
	return d, cancel
}

func (c *Client) webStart(ctx context.Context) (string, error) {
	c.webLogin = nil
	sdk, cancel := c.sdk(ctx)
	defer cancel()
	qr, err := sdk.QRCodeStart()
	if err != nil || qr == nil || qr.UID == "" || qr.Sign == "" || qr.Time == 0 || qr.QrcodeContent == "" {
		return "", errors.New("获取 115 网页二维码失败，请检查网络或稍后重试")
	}
	png, err := qr.QRCode()
	if err != nil {
		return "", errors.New("生成二维码失败")
	}
	c.webLogin = &webSession{qr, time.Now().Add(3 * time.Minute)}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

func (c *Client) webPoll(ctx context.Context) (string, error) {
	login := c.webLogin
	if login == nil || time.Now().After(login.expires) {
		c.webLogin = nil
		return "expired", nil
	}
	sdk, cancel := c.sdk(ctx)
	defer cancel()
	status, err := sdk.QRCodeStatus(login.qr)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return "waiting", nil
	}
	if err != nil || status == nil {
		return "", errors.New("无法查询扫码结果，请刷新二维码")
	}
	switch {
	case status.IsWaiting():
		return "waiting", nil
	case status.IsScanned():
		return "scanned", nil
	case status.IsAllowed():
		c.webLogin = nil
		cred, err := sdk.QRCodeLogin(login.qr)
		next := credentials{Web: cred}
		if err != nil || !next.valid() {
			return "", errors.New("115 网页登录未成功，请重新扫码确认")
		}
		if err = c.save(next); err != nil {
			return "", errors.New("保存 115 会话失败，请检查配置目录权限")
		}
		c.creds = next
		c.bound.Store(true)
		return "bound", nil
	default:
		c.webLogin = nil
		return "expired", nil
	}
}

func (c *Client) webList(ctx context.Context, id string, offset, limit int) ([]Entry, int, error) {
	sdk, cancel := c.sdk(ctx)
	defer cancel()
	req := sdk.NewRequest().ForceContentType("application/json;charset=UTF-8")
	res, err := driver.GetFiles(req, id, driver.WithOffset(int64(offset)), driver.WithLimit(int64(limit)), driver.WithShowDirEnable(true))
	if err != nil || res == nil || string(res.CategoryID) != id || res.Count < 0 {
		return nil, 0, errors.New("读取 115 网页目录失败，请检查网络、登录状态或重新扫码")
	}
	entries := make([]Entry, 0, len(res.Files))
	for _, f := range res.Files {
		e := Entry{ID: f.FileID, Name: f.Name, Size: int64(f.Size), PickCode: f.PickCode, SHA1: f.Sha1}
		if f.FileID == "" {
			e.ID = string(f.CategoryID)
			e.Dir = true
		}
		if e.ID == "" || e.Name == "" || e.Size < 0 {
			return nil, 0, errResponse
		}
		entries = append(entries, e)
	}
	return entries, res.Count, nil
}

func (c *Client) webDownload(ctx context.Context, pick string) (string, http.Header, error) {
	sdk, cancel := c.sdk(ctx)
	defer cancel()
	info, err := sdk.DownloadWithUA(pick, userAgent)
	if err != nil || info == nil || info.Url.Url == "" || info.PickCode != "" && info.PickCode != pick {
		return "", nil, errors.New("115 未返回下载链接，请检查网页登录状态和下载权限")
	}
	return info.Url.Url, downloadHeaders(info.Header), nil
}

// Forward transfer-specific cookies only, never the account session or API headers.
func downloadHeaders(in http.Header) http.Header {
	dst := &http.Request{Header: make(http.Header)}
	dst.Header.Set("User-Agent", userAgent)
	src := &http.Request{Header: in}
	for _, cookie := range src.Cookies() {
		switch strings.ToUpper(cookie.Name) {
		case "UID", "CID", "KID", "SEID", "DOMAIN", "PATH", "EXPIRES", "MAX-AGE", "SECURE", "HTTPONLY", "SAMESITE":
			continue
		}
		if cookie.Value != "" {
			dst.AddCookie(cookie)
		}
	}
	return dst.Header
}
