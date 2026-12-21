package queue

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func downloadClient() *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second}
	tr := &http.Transport{TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 60 * time.Second, DisableCompression: true}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, addr := range ips {
			ip := addr.IP
			if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errors.New("下载地址不可达")
	}
	return &http.Client{Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || r.URL.Scheme != "https" {
			return errors.New("不支持的下载跳转")
		}
		if r.URL.Host != via[0].URL.Host {
			r.Header.Del("Cookie")
			r.Header.Del("Authorization")
		}
		return nil
	}}
}

func (q *Queue) run(ctx context.Context, t Task, a *transfer) error {
	name := filepath.FromSlash(t.Path)
	temp := part(t.ID)
	if err := q.root.MkdirAll(filepath.Dir(name), 0750); err != nil {
		return errors.New("不能创建目标目录")
	}
	if st, err := q.root.Lstat(temp); err == nil && !st.Mode().IsRegular() {
		return errors.New("临时路径不是普通文件")
	}
	f, err := q.root.OpenFile(temp, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return errors.New("无法写入临时文件")
	}
	defer f.Close()
	for attempt := 0; attempt < 3; attempt++ {
		if attempt != 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		off, err := f.Seek(0, io.SeekEnd)
		if err != nil || off > t.Size {
			return errors.New("临时文件大小异常，请取消后重新添加")
		}
		if off == t.Size {
			break
		}
		err = q.fetch(ctx, t, a, f, off)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == 2 {
			return err
		}
	}
	if err = f.Sync(); err != nil {
		return errors.New("写入失败，请检查磁盘空间")
	}
	if validHash(t.sha) {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		h := sha1.New()
		buf := make([]byte, 256*1024)
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			n, e := f.Read(buf)
			h.Write(buf[:n])
			if e == io.EOF {
				break
			}
			if e != nil {
				return errors.New("读取校验失败")
			}
		}
		if !strings.EqualFold(fmt.Sprintf("%x", h.Sum(nil)), t.sha) {
			f.Close()
			q.root.Remove(temp)
			return errors.New("SHA-1 与网盘不一致，请重试")
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Link publishes a complete file atomically without replacing a pre-existing destination.
	if err = q.root.Link(temp, name); err != nil {
		src, e1 := q.root.Lstat(temp)
		dst, e2 := q.root.Lstat(name)
		if e1 != nil || e2 != nil || !os.SameFile(src, dst) {
			return errors.New("目标已存在，或下载目录不支持硬链接")
		}
	}
	q.root.Remove(temp)
	return nil
}

func (q *Queue) fetch(parent context.Context, t Task, a *transfer, f *os.File, off int64) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	link, headers, err := q.src.Download(ctx, t.pick)
	if err != nil {
		return err
	}
	if strings.HasPrefix(link, "http://") {
		link = "https://" + strings.TrimPrefix(link, "http://")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil {
		return errors.New("需要 HTTPS 下载地址")
	}
	for k, v := range headers {
		for _, s := range v {
			req.Header.Add(k, s)
		}
	}
	req.Header.Set("Accept-Encoding", "identity")
	if off > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
	}
	res, err := q.client.Do(req)
	if err != nil {
		return errors.New("下载连接失败，已隐藏临时链接")
	}
	defer res.Body.Close()
	if res.StatusCode == 200 && res.ContentLength >= 0 && res.ContentLength != t.Size {
		return errors.New("网盘文件大小已变化")
	}
	switch res.StatusCode {
	case 206:
		if res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", off, t.Size-1, t.Size) {
			return errors.New("网盘返回的续传范围不匹配")
		}
	case 200:
		if off > 0 {
			if err = f.Truncate(0); err != nil {
				return err
			}
			if _, err = f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			off = 0
		}
	default:
		return fmt.Errorf("下载返回 HTTP %d", res.StatusCode)
	}
	if res.ContentLength >= 0 && res.ContentLength != t.Size-off {
		return errors.New("网盘文件大小已变化")
	}
	timer := time.AfterFunc(90*time.Second, cancel)
	defer timer.Stop()
	buf := make([]byte, 128*1024)
	last, stamp := off, time.Now()
	for off < t.Size {
		n, e := res.Body.Read(buf[:min(int64(len(buf)), t.Size-off)])
		if n > 0 {
			timer.Reset(90 * time.Second)
			if _, err = f.Write(buf[:n]); err != nil {
				return errors.New("写入失败，请检查磁盘空间")
			}
			off += int64(n)
			q.mu.Lock()
			a.done = off
			if elapsed := time.Since(stamp); elapsed >= time.Second {
				a.speed = int64(float64(off-last) / elapsed.Seconds())
				last, stamp = off, time.Now()
			}
			q.mu.Unlock()
		}
		if e != nil && off < t.Size {
			return errors.New("传输中断，已保留进度")
		}
	}
	return nil
}
