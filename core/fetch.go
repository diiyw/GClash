package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Read one byte beyond the bound: a truncated YAML prefix can be a valid
// document that silently omits all routing rules.
func readDocument(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("订阅文件超过 %d MiB 限制", limit>>20)
	}
	return data, nil
}

const subscriptionFetchTimeout = 30 * time.Second

// The first request uses the normal HTTP transport even if the core is offline.
var fetchClient = &http.Client{Timeout: subscriptionFetchTimeout}

// FetchSubscription downloads and parses a subscription URL into nodes.
func FetchSubscription(ctx context.Context, sub Subscription) ([]Node, error) {
	nodes, _, err := FetchSubscriptionDocument(ctx, sub)
	return nodes, err
}

// SubscriptionUserInfo carries the quota a subscription server reports in its
// Subscription-Userinfo response header.
type SubscriptionUserInfo struct {
	Upload         int64
	Download       int64
	Total          int64
	ServerInterval int
	HomePage       string
	Expire         int64 // unix seconds, 0 when the server does not say
}

// FetchSubscriptionDocument also returns the proxy-groups the document shipped,
// which nodes may reference through dialer-proxy.
func FetchSubscriptionDocument(ctx context.Context, sub Subscription) ([]Node, []Group, error) {
	document, _, _, err := (*Engine)(nil).downloadSubscription(ctx, sub)
	return document.nodes, document.groups, err
}

// downloadSubscription fetches the document and reports the file name the
// server gave it, which is what the subscription is labelled with.
func downloadSubscription(ctx context.Context, client *http.Client, sub Subscription) (parsedSubscription, string, SubscriptionUserInfo, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.URL, nil)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	ua := sub.UserAgent
	if ua == "" {
		ua = "GClash/1.0 (mihomo)"
	}
	request.Header.Set("User-Agent", ua)
	response, err := client.Do(request)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, fmt.Errorf("gclash: subscription %s returned HTTP %d", sub.Name, response.StatusCode)
	}
	body, err := readDocument(response.Body, maxSubscriptionSize)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	document, err := parseSubscriptionDocument(body)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	prepareSubscription(document, sub)
	info := parseSubscriptionUserinfo(response.Header.Get("Subscription-Userinfo"))
	if hours, err := strconv.Atoi(response.Header.Get("Profile-Update-Interval")); err == nil && hours > 0 && hours <= 8760 {
		info.ServerInterval = hours
	}
	if page := response.Header.Get("Profile-Web-Page-Url"); validHTTP(page) {
		info.HomePage = page
	}
	return document, documentName(response, sub), info, nil
}

func prepareSubscription(document parsedSubscription, sub Subscription) {
	nodes, groups := document.nodes, document.groups
	for index := range nodes {
		// Original keeps the provider name so a user rename survives the next
		// refresh; Name is what the UI and the core see.
		nodes[index].Original = nodes[index].Name
		nodes[index].Name = sub.renameNode(nodes[index].Name)
		nodes[index].ID = newID() + "-" + fmt.Sprint(index)
		nodes[index].SubID = sub.ID
		nodes[index].Created = time.Now()
	}
	// Group members reference node names, so they follow the rename.
	for index := range groups {
		for member, name := range groups[index].Proxies {
			groups[index].Proxies[member] = sub.renameNode(name)
		}
	}
}

func (e *Engine) downloadSubscription(ctx context.Context, sub Subscription) (parsedSubscription, string, SubscriptionUserInfo, error) {
	var document parsedSubscription
	var file string
	var info SubscriptionUserInfo
	if sub.LocalYAML != "" {
		if len(sub.LocalYAML) > maxSubscriptionSize {
			return document, "", info, errors.New("本地 YAML 超过 4 MiB")
		}
		doc, err := parseProxyDocument([]byte(sub.LocalYAML))
		if err == nil {
			prepareSubscription(doc, sub)
		}
		return doc, "", info, err
	}
	client := *fetchClient
	client.Timeout = sub.FetchTimeout()
	if sub.DownloadMode == "direct" || sub.DownloadMode == "proxy" || sub.UseProxy {
		transport := &http.Transport{}
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = base.Clone()
		}
		transport.Proxy = nil
		if sub.DownloadMode == "proxy" || (sub.DownloadMode == "" && sub.UseProxy) {
			if e == nil || !e.ProcessAlive() {
				return document, "", info, errors.New("当前内核代理未运行")
			}
			e.mu.RLock()
			port := e.appliedPort
			e.mu.RUnlock()
			if port <= 0 {
				return document, "", info, errors.New("内核代理端口不可用")
			}
			transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)})
		}
		client.Transport = transport
		defer client.CloseIdleConnections()
		return downloadSubscription(ctx, &client, sub)
	}
	err := e.withProxyRetry(ctx, &client, "订阅 "+sub.Name, func(client *http.Client) error {
		var err error
		document, file, info, err = downloadSubscription(ctx, client, sub)
		return err
	})
	return document, file, info, err
}

// withProxyRetry repeats the entire fetch, including reading and validating
// the body. Each attempt gets its own timeout within the caller's context.
func (e *Engine) withProxyRetry(ctx context.Context, client *http.Client, operation string, fetch func(*http.Client) error) error {
	firstErr := fetch(client)
	if firstErr == nil || ctx.Err() != nil || e == nil || !e.ProcessAlive() {
		return firstErr
	}
	// A different route cannot fix a local file write or rename failure.
	if _, ok := errors.AsType[*os.PathError](firstErr); ok {
		return firstErr
	}
	if _, ok := errors.AsType[*os.LinkError](firstErr); ok {
		return firstErr
	}
	e.mu.RLock()
	port := e.appliedPort
	e.mu.RUnlock()
	if port <= 0 {
		return firstErr
	}

	e.Log("info", "%s 首次请求失败，正在通过当前代理重试", operation)
	proxy := &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)}
	transport := &http.Transport{}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	}
	transport.Proxy = http.ProxyURL(proxy)
	retry := *client
	retry.Transport = transport
	defer retry.CloseIdleConnections()
	if err := fetch(&retry); err != nil {
		return fmt.Errorf("首次请求失败（%w），当前代理重试失败（%w）", firstErr, err)
	}
	return nil
}

// parseSubscriptionUserinfo reads the quota header most subscription servers
// send: "upload=1234; download=5678; total=1000; expire=1712345678".
func parseSubscriptionUserinfo(header string) SubscriptionUserInfo {
	var info SubscriptionUserInfo
	for _, part := range strings.Split(header, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		number, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "upload":
			info.Upload = number
		case "download":
			info.Download = number
		case "total":
			info.Total = number
		case "expire":
			info.Expire = number
		}
	}
	return info
}

// documentName is the name of the downloaded document: the server's
// Content-Disposition file name when there is one, otherwise the last segment
// of the URL. Either way the subscription is labelled with a file name instead
// of its URL.
func documentName(response *http.Response, sub Subscription) string {
	if _, params, err := mime.ParseMediaType(response.Header.Get("Content-Disposition")); err == nil {
		if name := sanitizeFileName(params["filename"]); name != "" {
			return name
		}
	}
	return SubscriptionName(sub.URL)
}

// sanitizeFileName keeps a header value usable as a label.
func sanitizeFileName(raw string) string {
	name := strings.Trim(strings.TrimSpace(raw), `"'`)
	if index := strings.LastIndexAny(name, `/\`); index >= 0 {
		name = name[index+1:]
	}
	return strings.TrimSpace(name)
}

// RefreshDueSubscriptions updates enabled subscriptions whose refresh interval
// has elapsed. Each failure is kept on its own card and does not stop others.
func (e *Engine) RefreshDueSubscriptions(now time.Time) (updated, failed int) {
	for _, sub := range e.store.SubscriptionSummaries() {
		if !sub.Enabled || sub.URL == "" || sub.RefreshInterval() <= 0 {
			continue
		}
		if !sub.UpdatedAt.IsZero() && now.Sub(sub.UpdatedAt) < sub.RefreshInterval() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*sub.FetchTimeout())
		_, err := e.RefreshSubscription(ctx, sub.ID)
		cancel()
		if err != nil {
			failed++
		} else {
			updated++
		}
	}
	return updated, failed
}

type subscriptionRefresh struct {
	started time.Time
	count   int
}

// SubscriptionRefreshStarted returns the start of the active refresh, or zero
// when the subscription is idle.
func (e *Engine) SubscriptionRefreshStarted(id string) time.Time {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.refreshes[id].started
}

// RefreshSubscription downloads the subscription and stores its nodes.
func (e *Engine) RefreshSubscription(ctx context.Context, id string) ([]Node, error) {
	target, found := e.store.subscriptionForRefresh(id)
	if !found {
		return nil, fmt.Errorf("gclash: subscription %s does not exist", id)
	}
	e.mu.Lock()
	if e.refreshes == nil {
		e.refreshes = make(map[string]subscriptionRefresh)
	}
	refresh := e.refreshes[id]
	if refresh.count == 0 {
		refresh.started = time.Now()
	}
	refresh.count++
	e.refreshes[id] = refresh
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		refresh := e.refreshes[id]
		refresh.count--
		if refresh.count == 0 {
			delete(e.refreshes, id)
		} else {
			e.refreshes[id] = refresh
		}
	}()

	document, file, info, err := e.downloadSubscription(ctx, target)
	if err != nil {
		e.setError(err)
		_ = e.store.recordRefreshError(target, err)
		return nil, err
	}
	err = e.UpdateConfig(func(draft *Store) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, ok := draft.subscriptionForRefresh(id)
		if !ok || !current.sameRequest(target) {
			return errStaleSubscription
		}
		return draft.replaceSubscriptionDocument(id, document, file, &info)
	})
	if err != nil {
		_ = e.store.recordRefreshError(target, err)
		return nil, err
	}
	return document.nodes, nil
}
