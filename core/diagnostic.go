package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// ExitCheck keeps the response and transport error separate. A reachable
// public page alone does not establish account access or playback rights.
type ExitCheck struct {
	Service           string
	Latency           time.Duration
	Err               error
	StatusCode        int
	Summary           string
	Accessible        bool
	IP, Location, Org string
}

var serviceChecks = []struct{ label, address string }{
	{"IP", "https://api.ipquery.io/?format=json"},
	{"Google", "https://www.gstatic.com/generate_204"},
	{"GitHub", "https://github.com/"},
	{"YouTube Premium", "https://www.youtube.com/premium"},
	{"Netflix", "https://www.netflix.com/title/80018499"},
	{"ChatGPT", "https://chatgpt.com/"},
}

// PendingExitChecks lists the targets in display order without network access.
func PendingExitChecks() []ExitCheck {
	checks := make([]ExitCheck, len(serviceChecks))
	for i, service := range serviceChecks {
		checks[i].Service = service.label
	}
	return checks
}

// CheckExit returns the plain-text report for callers that do not render rows.
func (e *Engine) CheckExit(ctx context.Context) (string, error) {
	checks, err := e.CheckExitDetails(ctx)
	if err != nil {
		return "", err
	}
	lines := make([]string, len(checks))
	for i, r := range checks {
		if r.Err != nil {
			lines[i] = r.Service + " · " + r.Err.Error()
			continue
		}
		text := r.Summary
		switch {
		case r.IP != "":
			text = strings.TrimSpace(r.IP + "  " + r.Location + "  " + r.Org)
		case r.StatusCode < 200 || r.StatusCode >= 300:
			text = fmt.Sprintf("HTTP %d · %s", r.StatusCode, text)
		case r.Accessible && r.Service == "Netflix":
			text += "，播放需账号验证"
		case r.Accessible && r.Service == "ChatGPT":
			text += "，账号权限未检测"
		}
		lines[i] = fmt.Sprintf("%s   %s   (%d ms)", r.Service, text, r.Latency.Milliseconds())
	}
	return strings.Join(lines, "\n\n"), nil
}

// CheckExitDetails uses only the running mixed listener. A failed request must
// never fall back to the application's own network.
func (e *Engine) CheckExitDetails(ctx context.Context) ([]ExitCheck, error) {
	e.mu.RLock()
	port := e.appliedPort
	e.mu.RUnlock()
	if !e.ProcessAlive() || port <= 0 {
		return nil, errors.New("请先启动内核")
	}
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))})}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	return runChecks(ctx, client), nil
}

func runChecks(ctx context.Context, client *http.Client) []ExitCheck {
	results := PendingExitChecks()
	var wg sync.WaitGroup
	for i, service := range serviceChecks {
		wg.Go(func() {
			result := &results[i]
			start := time.Now()
			req, err := http.NewRequestWithContext(ctx, "GET", service.address, nil)
			if err != nil {
				result.Err = err
				return
			}
			req.Header.Set("Accept-Language", "en-US")
			resp, err := client.Do(req)
			if err != nil {
				result.Err = err
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				result.Err = err
				return
			}
			result.Latency = time.Since(start)
			result.StatusCode = resp.StatusCode
			result.Summary, result.Accessible = result.classify(data)
		})
	}
	wg.Wait()
	return results
}

func (r *ExitCheck) classify(body []byte) (string, bool) {
	if r.StatusCode == http.StatusTooManyRequests {
		return "请求过多", false
	}
	text := strings.ToLower(string(body))
	if r.StatusCode == 451 || strings.Contains(text, "not available in your country") || strings.Contains(text, "not available in your region") || strings.Contains(text, "unsupported_country_region_territory") {
		return "地区受限", false
	}
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		return "无法确认", false
	}
	switch r.Service {
	case "IP":
		var info struct {
			IP       string
			Location struct {
				CountryCode          string `json:"country_code"`
				Country, State, City string
			}
			ISP struct{ ASN, Org, ISP string }
		}
		if json.Unmarshal(body, &info) != nil || net.ParseIP(info.IP) == nil {
			return "出口信息不可用", false
		}
		r.IP = info.IP
		r.Org = strings.TrimSpace(info.ISP.ASN + " " + cmp.Or(info.ISP.Org, info.ISP.ISP))
		loc := info.Location
		places := []string{}
		for _, place := range []string{cmp.Or(loc.CountryCode, loc.Country), loc.State, loc.City} {
			if place != "" && (len(places) == 0 || places[len(places)-1] != place) {
				places = append(places, place)
			}
		}
		r.Location = strings.Join(places, " · ")
		return "可访问", true
	case "Netflix":
		if strings.Contains(text, "80018499") && strings.Contains(text, "og:title") {
			return "片目可访问", true
		}
	case "YouTube Premium":
		if strings.Contains(text, "premium is not available") {
			return "地区受限", false
		}
		if strings.Contains(text, "purchasebutton") || strings.Contains(text, "start trial") {
			return "入口可访问", true
		}
	case "ChatGPT":
		if strings.Contains(text, "chatgpt") && !strings.Contains(text, "challenge-platform") {
			return "首页可访问", true
		}
	default:
		return "可访问", true
	}
	return "解锁状态未知", false
}

// Redact credentials and remote URLs before displaying the applied YAML.
func (e *Engine) ConfigPreview() (string, error) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(e.Config()), &root); err != nil {
		return "", err
	}
	var mask func(*yaml.Node)
	mask = func(n *yaml.Node) {
		for i, item := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 1 {
				k := strings.ToLower(n.Content[i-1].Value)
				if strings.Contains(k, "password") || strings.Contains(k, "secret") || strings.Contains(k, "token") || strings.Contains(k, "auth") || strings.Contains(k, "key") || k == "uuid" || k == "username" || k == "headers" || k == "header" || k == "url" || k == "users" || k == "psk" {
					item.SetString("***")
					item.Content = nil
					continue
				}
			}
			if item.Kind == yaml.ScalarNode && strings.Contains(item.Value, "://") {
				item.SetString("***")
			}
			mask(item)
		}
	}
	mask(&root)
	b, err := yaml.Marshal(&root)
	return string(b), err
}

func (e *Engine) DiagnosticReport(ctx context.Context) string {
	s := e.Snapshot()
	cfg := e.store.SettingsSnapshot()
	var b strings.Builder
	fmt.Fprintf(&b, "mihomo %s   ·   %s\n混合端口 %d   ·   TUN %t   ·   系统代理 %t\n配置版本 %d   ·   规则 %d\n", s.Version, s.Mode, s.MixedPort, s.Tun, s.SystemProxy, e.ConfigRevision(), e.store.RuleList().Len())
	for _, sub := range e.store.SubscriptionSummaries() {
		if !sub.Enabled {
			continue
		}
		edit, _, _ := e.store.SubscriptionForEdit(sub.ID)
		fmt.Fprintf(&b, "\n%s   %d 个节点   ·   覆写 %t", sub.Name, sub.NodeCount, edit.Overrides.YAML() != "")
	}
	fmt.Fprintf(&b, "\n全局覆写 %t   ·   代理链 %t\n", cfg.Overrides.YAML() != "", cfg.Chain.Enabled)
	if client := e.Client(); client != nil && s.Running {
		live, err := client.Configs(ctx)
		if err != nil {
			fmt.Fprintln(&b, err)
		} else {
			fmt.Fprintf(&b, "控制器正常   ·   HTTP %d   SOCKS %d   Redir %d   TProxy %d\n", live.HTTP, live.SOCKS, live.Redir, live.TProxy)
		}
	}
	if s.Error != "" {
		fmt.Fprintln(&b, s.Error)
	}
	return b.String()
}
