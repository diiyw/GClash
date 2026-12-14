package core

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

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
	Upload   int64
	Download int64
	Total    int64
	Expire   int64 // unix seconds, 0 when the server does not say
}

// FetchSubscriptionDocument also returns the proxy-groups the document shipped,
// which nodes may reference through dialer-proxy.
func FetchSubscriptionDocument(ctx context.Context, sub Subscription) ([]Node, []Group, error) {
	document, _, _, err := downloadSubscription(ctx, fetchClient, sub)
	return document.nodes, document.groups, err
}

// downloadSubscription fetches the document and reports the file name the
// server gave it, which is what the subscription is labelled with.
func downloadSubscription(ctx context.Context, client *http.Client, sub Subscription) (parsedSubscription, string, SubscriptionUserInfo, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.URL, nil)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	request.Header.Set("User-Agent", "GClash/1.0 (mihomo)")
	response, err := client.Do(request)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, fmt.Errorf("gclash: subscription %s returned HTTP %d", sub.Name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
	document, err := parseSubscriptionDocument(body)
	if err != nil {
		return parsedSubscription{}, "", SubscriptionUserInfo{}, err
	}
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
	info := parseSubscriptionUserinfo(response.Header.Get("Subscription-Userinfo"))
	return document, documentName(response, sub), info, nil
}

func (e *Engine) downloadSubscription(ctx context.Context, sub Subscription) (parsedSubscription, string, SubscriptionUserInfo, error) {
	document, file, info, err := downloadSubscription(ctx, fetchClient, sub)
	if err == nil || ctx.Err() != nil || !e.ProcessAlive() {
		return document, file, info, err
	}
	e.mu.RLock()
	port := e.appliedPort
	e.mu.RUnlock()
	if port <= 0 {
		return document, file, info, err
	}

	e.Log("info", "订阅 %s 首次拉取失败，正在通过当前代理重试", sub.Name)
	proxy := &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxy)
	client := &http.Client{Transport: transport, Timeout: subscriptionFetchTimeout}
	defer client.CloseIdleConnections()
	document, file, info, retryErr := downloadSubscription(ctx, client, sub)
	if retryErr != nil {
		retryErr = fmt.Errorf("首次请求失败（%w），当前代理重试失败（%w）", err, retryErr)
	}
	return document, file, info, retryErr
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
	for _, sub := range e.store.Snapshot().Subscriptions {
		if !sub.Enabled || sub.Interval <= 0 {
			continue
		}
		if !sub.UpdatedAt.IsZero() && now.Sub(sub.UpdatedAt) < time.Duration(sub.Interval)*time.Hour {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	state := e.store.Snapshot()
	var target Subscription
	found := false
	for _, sub := range state.Subscriptions {
		if sub.ID == id {
			target, found = sub, true
			break
		}
	}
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
		_ = e.store.SetSubscriptionError(id, err)
		return nil, err
	}
	// The label follows the downloaded file name while the user has not picked
	// one, so the card never shows a long URL.
	if err := e.store.SetSubscriptionFileName(id, file); err != nil {
		return nil, err
	}
	if err := e.store.SetSubscriptionUserInfo(id, info); err != nil {
		return nil, err
	}
	if err := e.store.replaceSubscriptionDocument(id, document); err != nil {
		return nil, err
	}
	if err := e.Apply(); err != nil {
		return nil, err
	}
	return document.nodes, nil
}
