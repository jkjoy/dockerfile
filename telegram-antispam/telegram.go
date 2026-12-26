package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

type telegram struct {
	endpoint string
	client   *http.Client
}

func newTelegram(token string) telegram {
	return telegram{
		endpoint: "https://api.telegram.org/bot" + token + "/",
		client: &http.Client{
			// The URL contains the bot token. Never follow redirects or log raw errors.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type response struct {
	OK         bool            `json:"ok"`
	Code       int             `json:"error_code"`
	Result     json.RawMessage `json:"result"`
	Parameters struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (api telegram) post(ctx context.Context, method string, data []byte) response {
	timeout := 12 * time.Second
	if method == "getUpdates" {
		timeout = 55 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.endpoint+method, bytes.NewReader(data))
	if err != nil {
		return response{}
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := api.client.Do(req)
	if err != nil {
		return response{}
	}
	defer res.Body.Close()
	var r response
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&r); err != nil {
		if res.StatusCode >= 400 {
			return response{Code: res.StatusCode}
		}
		return response{}
	}
	return r
}

func (api telegram) call(ctx context.Context, method string, args map[string]any, out any) error {
	data, err := json.Marshal(args)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		r := api.post(ctx, method, data)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.OK {
			if out == nil {
				if string(r.Result) == "true" {
					return nil
				}
			} else if json.Unmarshal(r.Result, out) == nil {
				return nil
			}
			return fmt.Errorf("%s: invalid Telegram result", method)
		}

		err := fmt.Errorf("%s: Telegram error %d", method, r.Code)
		if r.Code == 0 {
			err = fmt.Errorf("%s: network failure or invalid response", method)
		}
		if method == "getUpdates" {
			if r.Code == 401 || r.Code == 404 || r.Code == 409 {
				return err
			}
		} else if (method == "sendPoll" || method == "sendMessage") && r.Code != 429 {
			// A lost response may mean Telegram already posted the poll or notice.
			return err
		} else if attempt >= 2 || (r.Code != 0 && r.Code < 500 && r.Code != 429) {
			return err
		}
		delay := max(1<<min(attempt, 5), r.Parameters.RetryAfter)
		log.Printf("%v; retry in %ds", err, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(delay) * time.Second):
		}
	}
}
