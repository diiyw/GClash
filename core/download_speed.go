package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	downloadTestURL   = "https://speed.cloudflare.com/__down?bytes=10000000"
	downloadTestBytes = 10_000_000
	downloadTimeout   = 10 * time.Second
)

// TestDownloads measures bytes per second through each requested node. A
// failed probe has rate -1. Cancellation returns the results already measured.
func (e *Engine) TestDownloads(ctx context.Context, names []string, progress func(int, int)) (map[string]int64, error) {
	return e.testDownloads(ctx, names, downloadTestURL, progress)
}

func (e *Engine) testDownloads(ctx context.Context, names []string, testURL string, progress func(int, int)) (map[string]int64, error) {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil, errors.New("内核未运行，无法测试下载速度")
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	proxies, err := client.Proxies(probe)
	cancel()
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return !testableType(proxies[name].Type)
	})
	results := make(map[string]int64, len(names))
	if len(names) == 0 {
		return results, nil
	}

	// Work from the running config and preserve selector choices used by
	// dialer-proxy. The temporary selector only receives test downloads.
	e.mu.RLock()
	active := e.downloadConfig
	e.mu.RUnlock()
	var applied map[string]any
	if err := yaml.Unmarshal([]byte(active), &applied); err != nil {
		return nil, err
	}
	groups, _ := applied["proxy-groups"].([]any)
	selector := "gclash-download"
	for proxies[selector].Type != "" {
		selector += "-"
	}
	groups = append(groups, map[string]any{"name": selector, "type": "select", "proxies": names})
	secret := rand.Text()
	config, err := yaml.Marshal(map[string]any{
		"log-level":           "info",
		"external-controller": "127.0.0.1:0",
		"secret":              secret,
		"proxies":             applied["proxies"],
		"proxy-groups":        groups,
		"proxy-providers":     applied["proxy-providers"],
		"ipv6":                applied["ipv6"],
		"dns":                 applied["dns"],
		"listeners": []map[string]any{{
			"name": "download", "type": "http", "listen": "127.0.0.1", "port": 0, "proxy": selector,
			"users": []map[string]string{{"username": "gclash", "password": secret}},
		}},
	})
	if err != nil {
		return nil, err
	}
	e.mu.RLock()
	binary := e.binary
	e.mu.RUnlock()
	controller, proxy, stop, err := startDownloadCore(ctx, binary, config, secret)
	if err != nil {
		return nil, err
	}
	defer stop()

	probe, cancel = context.WithTimeout(ctx, 4*time.Second)
	for group, outlet := range proxies {
		if strings.EqualFold(outlet.Type, "Selector") && outlet.Now != "" {
			if err := controller.Select(probe, group, outlet.Now); err != nil {
				cancel()
				return nil, err
			}
		}
	}
	cancel()
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true, DisableCompression: true}
	downloader := &http.Client{Transport: transport}
	for index, name := range names {
		attempt, cancel := context.WithTimeout(ctx, downloadTimeout)
		if err := controller.Select(attempt, selector, name); err != nil {
			cancel()
			return results, err
		}
		rate := measureDownload(attempt, downloader, testURL)
		cancel()
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		results[name] = rate
		if progress != nil {
			progress(index+1, len(names))
		}
	}
	return results, nil
}

// Both ports are assigned by the OS. Mihomo reports the bound addresses when
// its controller and authenticated loopback listener are ready.
func startDownloadCore(ctx context.Context, binary string, config []byte, secret string) (*Client, *url.URL, func(), error) {
	dir, err := os.MkdirTemp("", "gclash-download-")
	if err != nil {
		return nil, nil, nil, err
	}
	child, cancel := context.WithCancel(ctx)
	command := exec.CommandContext(child, binary, "-d", dir, "-f", "-")
	command.Stdin = bytes.NewReader(config)
	command.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "CLASH_") })
	prepareProcess(command)
	output, err := command.StdoutPipe()
	if err == nil {
		command.Stderr = command.Stdout
		err = command.Start()
	}
	if err != nil {
		cancel()
		_ = os.RemoveAll(dir)
		return nil, nil, nil, err
	}
	type addresses struct{ controller, proxy string }
	ready := make(chan addresses, 1)
	done := make(chan struct{})
	tail := &tailBuffer{}
	go func() {
		defer close(done)
		var addr addresses
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = tail.Write(scanner.Bytes())
			if addr.controller != "" && addr.proxy != "" {
				continue
			}
			if _, message, ok := strings.Cut(line, ` msg="`); ok {
				line = strings.TrimSuffix(message, `"`)
			}
			if rest, ok := strings.CutPrefix(line, "RESTful API listening at: "); ok {
				addr.controller = loopbackAddress(rest)
			}
			if rest, ok := strings.CutPrefix(line, "HTTP[download] proxy listening at: "); ok {
				addr.proxy = loopbackAddress(rest)
			}
			if addr.controller != "" && addr.proxy != "" {
				ready <- addr
			}
		}
		// Close the pipe before waiting, including if a line exceeds the scanner limit.
		_ = output.Close()
		_ = command.Wait()
	}()
	stop := func() {
		cancel()
		<-done
		_ = os.RemoveAll(dir)
	}
	startup := time.NewTimer(10 * time.Second)
	defer startup.Stop()
	select {
	case addr := <-ready:
		controller, err := NewClient(addr.controller, secret)
		if err != nil {
			stop()
			return nil, nil, nil, err
		}
		proxy := &url.URL{Scheme: "http", Host: addr.proxy, User: url.UserPassword("gclash", secret)}
		return controller, proxy, stop, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-startup.C:
		err = errors.New("等待下载测速内核启动超时")
	case <-done:
		err = fmt.Errorf("下载测速内核启动失败：%s", tail.tail())
	}
	stop()
	return nil, nil, nil, err
}

func loopbackAddress(message string) string {
	address, err := netip.ParseAddrPort(strings.TrimSpace(message))
	if err != nil || address.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || address.Port() == 0 {
		return ""
	}
	return address.String()
}

func measureDownload(ctx context.Context, client *http.Client, testURL string) int64 {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, testURL, nil)
	if err != nil {
		return -1
	}
	request.Header.Set("Cache-Control", "no-cache")
	response, err := client.Do(request)
	if err != nil {
		return -1
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return -1
	}
	started := time.Now()
	size, err := io.Copy(io.Discard, io.LimitReader(response.Body, downloadTestBytes))
	if size == 0 || (err != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return -1
	}
	return max(1, int64(float64(size)/time.Since(started).Seconds()))
}
