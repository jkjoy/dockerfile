package cloud

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type credentials struct {
	Web             *webCredential `json:",omitempty"`
	Access, Refresh string
	Expires         time.Time
}

func (c *Client) load(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	c.path = filepath.Join(dir, "cloud.enc")
	blob, err := os.ReadFile(c.path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	keyPath := filepath.Join(dir, "cloud.key")
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) && missing {
		key = make([]byte, 32)
		rand.Read(key)
		f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		if _, err = f.Write(key); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	} else if err != nil {
		return err
	}
	if len(key) != 32 {
		return errors.New("115 凭据密钥无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	c.aead, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil || missing {
		return err
	}
	plain, err := c.aead.Open(nil, nil, blob, nil)
	if err != nil || json.Unmarshal(plain, &c.creds) != nil || !c.creds.valid() {
		return errors.New("115 凭据损坏或密钥不匹配")
	}
	c.bound.Store(true)
	return nil
}

func (c *Client) save(next credentials) error {
	plain, err := json.Marshal(next)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(c.path), ".cloud-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(c.aead.Seal(nil, nil, plain, nil)); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), c.path)
}
