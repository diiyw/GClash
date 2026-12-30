package core

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Credentials stay outside State, including local and remote exports.
type WebDAV struct {
	URL, User, Password, Passphrase string
	Hours                           int
}

func (d WebDAV) validate() error {
	u, err := url.Parse(d.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return errors.New("请填写已有的 HTTPS WebDAV 目录，不含账号、参数或片段")
	}
	if len(d.Passphrase) < 8 {
		return errors.New("请填写至少 8 字节的备份加密口令")
	}
	if d.Hours < 0 || d.Hours > 8760 {
		return errors.New("自动备份间隔应为 0–8760 小时")
	}
	return nil
}

func (s *Store) WebDAV() WebDAV {
	var d WebDAV
	if data, err := os.ReadFile(filepath.Join(s.Dir(), "webdav.json")); err == nil {
		_ = json.Unmarshal(data, &d)
	}
	return d
}

func (s *Store) SaveWebDAV(d WebDAV) error {
	file := filepath.Join(s.Dir(), "webdav.json")
	if d.URL == "" {
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := d.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(s.Dir(), ".webdav-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(data)
	if err = errors.Join(writeErr, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), file)
}

var backupName = regexp.MustCompile(`^GClash-[0-9]{8}T[0-9]{6}Z-[a-zA-Z0-9_-]+\.gcb$`)

const maxBackup = 128 << 20

func (d WebDAV) request(ctx context.Context, method, name string, data []byte) ([]byte, error) {
	if err := d.validate(); err != nil {
		return nil, err
	}
	if name != "" && !backupName.MatchString(name) {
		return nil, errors.New("备份文件名无效")
	}
	address := strings.TrimRight(d.URL, "/") + "/" + name
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if d.User != "" {
		req.SetBasicAuth(d.User, d.Password)
	}
	if method == "PROPFIND" {
		req.Header.Set("Depth", "1")
		req.Header.Set("Content-Type", "application/xml")
	} else if method == "PUT" {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("If-None-Match", "*")
	}
	client := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("WebDAV %s · %s", method, response.Status)
	}
	b, err := io.ReadAll(io.LimitReader(response.Body, maxBackup+1))
	if len(b) > maxBackup {
		return nil, errors.New("备份超过大小限制")
	}
	return b, err
}

func (d WebDAV) List(ctx context.Context) ([]string, error) {
	data, err := d.request(ctx, "PROPFIND", "", []byte(`<propfind xmlns="DAV:"><prop><getlastmodified/></prop></propfind>`))
	if err != nil {
		return nil, err
	}
	var list struct {
		Files []struct {
			Href string `xml:"href"`
		} `xml:"response"`
	}
	if err = xml.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	var names []string
	for _, item := range list.Files {
		if u, err := url.Parse(item.Href); err == nil {
			name := path.Base(u.Path)
			if backupName.MatchString(name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	slices.Reverse(names)
	return names, nil
}

func (d WebDAV) aead(salt []byte) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, d.Passphrase, salt, 600000, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

const backupMagic = "GCLASH01"

func (d WebDAV) Upload(ctx context.Context, store *Store) (string, error) {
	if err := d.validate(); err != nil {
		return "", err
	}
	plain, err := store.ExportJSON()
	if err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	box, err := d.aead(salt)
	if err != nil {
		return "", err
	}
	name := "GClash-" + time.Now().UTC().Format("20060102T150405Z") + "-" + rand.Text()[:8] + ".gcb"
	header := append([]byte(backupMagic), salt...)
	payload := box.Seal(header, nil, plain, []byte(name))
	if len(payload) > maxBackup {
		return "", errors.New("加密备份超过 128 MiB")
	}
	_, err = d.request(ctx, "PUT", name, payload)
	return name, err
}

func (d WebDAV) Restore(ctx context.Context, name string, e *Engine) error {
	if !backupName.MatchString(name) {
		return errors.New("请先选择历史备份")
	}
	data, err := d.request(ctx, "GET", name, nil)
	if err != nil {
		return err
	}
	offset := len(backupMagic) + 16
	if len(data) <= offset || !bytes.HasPrefix(data, []byte(backupMagic)) {
		return errors.New("备份格式错误")
	}
	box, err := d.aead(data[len(backupMagic):offset])
	if err != nil {
		return err
	}
	plain, err := box.Open(nil, nil, data[offset:], []byte(name))
	if err != nil {
		return errors.New("备份口令不正确或文件损坏")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return e.UpdateConfig(func(draft *Store) error {
		// Never launch an executable selected by another machine.
		old := draft.SettingsSnapshot()
		if err := e.store.WriteBackup(); err != nil {
			return err
		}
		if err := draft.ImportJSON(plain); err != nil {
			return err
		}
		return draft.Update(func(state *State) error {
			state.Settings.CoreBinary = old.CoreBinary
			state.Settings.SystemProxy = old.SystemProxy
			state.Settings.Tun = old.Tun
			return nil
		})
	})
}

func (e *Engine) BackupIfDue(ctx context.Context, now time.Time) {
	d := e.store.WebDAV()
	if d.Hours <= 0 {
		return
	}
	stamp := filepath.Join(e.store.Dir(), "webdav.last")
	if st, err := os.Stat(stamp); err == nil && now.Sub(st.ModTime()) < time.Duration(d.Hours)*time.Hour {
		return
	}
	name, err := d.Upload(ctx, e.store)
	if err == nil {
		err = os.WriteFile(stamp, []byte(name), 0600)
	}
	if err != nil {
		e.Log("error", "WebDAV 自动备份失败：%v", err)
	} else {
		e.Log("info", "已备份至 WebDAV：%s", name)
	}
}
