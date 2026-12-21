package cloud

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

type device struct {
	UID, Sign, QRCode string
	Time              json.Number
	verifier          string
	expires           time.Time
}

func (c *Client) Start(ctx context.Context) (string, error) {
	if err := c.lock(ctx); err != nil {
		return "", err
	}
	defer c.unlock()
	if c.clientID == "" {
		return c.webStart(ctx)
	}
	var random [32]byte
	rand.Read(random[:])
	d := device{verifier: hex.EncodeToString(random[:]), expires: time.Now().Add(5 * time.Minute)}
	h := sha256.Sum256([]byte(d.verifier))
	res, err := c.request(ctx, http.MethodPost, c.passport+"authDeviceCode", url.Values{
		"client_id": {c.clientID}, "code_challenge_method": {"sha256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(h[:])},
	}, "")
	if err != nil {
		return "", err
	}
	if json.Unmarshal(res.Data, &d) != nil || d.UID == "" || d.Time == "" || d.Sign == "" || d.QRCode == "" {
		return "", errResponse
	}
	png, err := qrcode.Encode(d.QRCode, qrcode.Medium, 300)
	if err != nil {
		return "", errors.New("无法生成授权二维码")
	}
	c.login = &d
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

func (c *Client) Poll(ctx context.Context) (string, error) {
	if err := c.lock(ctx); err != nil {
		return "", err
	}
	defer c.unlock()
	if c.clientID == "" {
		return c.webPoll(ctx)
	}
	d := c.login
	if d == nil || time.Now().After(d.expires) {
		c.login = nil
		return "expired", nil
	}
	res, err := c.request(ctx, http.MethodGet, c.status, url.Values{"uid": {d.UID}, "time": {d.Time.String()}, "sign": {d.Sign}}, "")
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return "waiting", nil
	}
	if err != nil {
		return "", err
	}
	var result struct{ Status json.Number }
	if json.Unmarshal(res.Data, &result) != nil {
		return "", errResponse
	}
	switch result.Status {
	case "0":
		return "waiting", nil
	case "1":
		return "scanned", nil
	case "2":
		err := c.exchange(ctx, "deviceCodeToToken", url.Values{"uid": {d.UID}, "code_verifier": {d.verifier}})
		if err != nil {
			return "", err
		}
		c.login = nil
		return "bound", nil
	case "-1", "-2":
		c.login = nil
		return "expired", nil
	default:
		return "", errResponse
	}
}

func (c *Client) Bind(ctx context.Context, refreshToken string) error {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" || len(refreshToken) > 16384 {
		return errors.New("请填写有效的 Refresh Token")
	}
	if err := c.lock(ctx); err != nil {
		return err
	}
	defer c.unlock()
	if err := c.refresh(ctx, refreshToken); err != nil {
		return err
	}
	c.webLogin = nil
	c.login = nil
	return nil
}

func (c *Client) refresh(ctx context.Context, token string) error {
	return c.exchange(ctx, "refreshToken", url.Values{"refresh_token": {token}})
}

func (c *Client) exchange(ctx context.Context, path string, args url.Values) error {
	res, err := c.request(ctx, http.MethodPost, c.passport+path, args, "")
	if err != nil {
		return err
	}
	var data struct {
		Access  string      `json:"access_token"`
		Refresh string      `json:"refresh_token"`
		TTL     json.Number `json:"expires_in"`
	}
	if json.Unmarshal(res.Data, &data) != nil || data.Access == "" {
		return errResponse
	}
	if data.Refresh == "" {
		data.Refresh = args.Get("refresh_token")
	}
	if data.Refresh == "" {
		return errResponse
	}
	seconds, err := data.TTL.Int64()
	if err != nil || seconds <= 0 || seconds > 86400 {
		seconds = 3600
	}
	ttl := time.Duration(seconds) * time.Second
	next := credentials{Access: data.Access, Refresh: data.Refresh, Expires: time.Now().Add(ttl - min(time.Minute, ttl/10))}
	if err := c.save(next); err != nil {
		// A successfully rotated token cannot be recovered from the old file.
		if args.Get("refresh_token") == c.creds.Refresh && c.Bound() {
			c.creds = next
		}
		return errors.New("115 凭据写入失败，请检查配置目录权限并重新授权")
	}
	c.creds = next
	c.bound.Store(true)
	return nil
}

func (c *Client) Unbind() error {
	c.gate <- struct{}{}
	defer c.unlock()
	if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("无法清除 115 凭据")
	}
	c.creds = credentials{}
	c.webLogin = nil
	c.login = nil
	c.bound.Store(false)
	return nil
}
