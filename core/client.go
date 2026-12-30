package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// Client talks to the RESTful API of the mihomo process. GClash never links
// the core into its own binary: every operation below is an HTTP call to the
// separately started process.
type Client struct {
	base   string
	secret string
	http   *http.Client
}

// NewClient validates the controller address from the settings.
func NewClient(addr, secret string) (*Client, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, fmt.Errorf("未配置外部控制器地址，无法连接内核")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	parsed, err := url.Parse(addr)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("外部控制器地址无效：%q", addr)
	}
	return &Client{
		base:   strings.TrimRight(parsed.String(), "/"),
		secret: secret,
		http: &http.Client{
			// Proxy must stay nil: the control channel is local and setting
			// the system proxy would otherwise loop requests through the core.
			Transport: &http.Transport{
				Proxy:               nil,
				DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
				MaxIdleConnsPerHost: 4,
			},
		},
	}, nil
}

// Address reports the controller base URL the client talks to.
func (c *Client) Address() string { return c.base }

// Secret reports the bearer token sent with every request.
func (c *Client) Secret() string { return c.secret }

// openStream opens one of mihomo's WebSocket endpoints the way zashboard's
// createClashWebSocket does: an authenticated ws:// URL and a token query.
// Cancelling the context closes the socket and unblocks the JSON reader.
func (c *Client) openStream(ctx context.Context, path string, query url.Values) (*websocket.Conn, func(), error) {
	parsed, err := url.Parse(c.base)
	if err != nil {
		return nil, nil, err
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return nil, nil, fmt.Errorf("外部控制器协议不支持 WebSocket：%q", parsed.Scheme)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + path
	if c.secret != "" {
		if query == nil {
			query = url.Values{}
		}
		query.Set("token", c.secret)
	}
	parsed.RawQuery = query.Encode()
	config, err := websocket.NewConfig(parsed.String(), c.base)
	if err != nil {
		return nil, nil, err
	}
	if c.secret != "" {
		config.Header.Set("Authorization", "Bearer "+c.secret)
	}
	config.Dialer = &net.Dialer{Timeout: 3 * time.Second}
	conn, err := config.DialContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	// DialContext only bounds the handshake; closing the socket is what
	// unblocks an in-flight JSON.Receive when the engine cancels the stream.
	closed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-closed:
		}
	}()
	stop := func() {
		close(closed)
		_ = conn.Close()
	}
	return conn, stop, nil
}

// TrafficValue is one /traffic frame. mihomo publishes the exact per-second
// blip that zashboard charts, along with the running byte totals.
type TrafficValue struct {
	Up        int64 `json:"up"`
	Down      int64 `json:"down"`
	UpTotal   int64 `json:"upTotal"`
	DownTotal int64 `json:"downTotal"`
}

// Traffic subscribes to the one-second traffic stream. The callback runs in
// the reader goroutine; callers cancel the context and wait for it to return.
func (c *Client) Traffic(ctx context.Context, report func(TrafficValue)) error {
	conn, stop, err := c.openStream(ctx, "/traffic", nil)
	if err != nil {
		return err
	}
	defer stop()
	for {
		var value TrafficValue
		if err := websocket.JSON.Receive(conn, &value); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		report(value)
	}
}

// MemoryStream subscribes to mihomo's WebSocket memory stream. The first frame
// is the synthetic zero used to start charts at the baseline.
func (c *Client) MemoryStream(ctx context.Context, report func(MemoryValue)) error {
	conn, stop, err := c.openStream(ctx, "/memory", nil)
	if err != nil {
		return err
	}
	defer stop()
	first := true
	for {
		var value MemoryValue
		if err := websocket.JSON.Receive(conn, &value); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if first && value.Inuse == 0 {
			first = false
			continue
		}
		first = false
		report(value)
	}
}

// LogStream subscribes to the structured core log stream.
func (c *Client) LogStream(ctx context.Context, level string, report func(level, message string)) error {
	query := url.Values{"level": []string{LogLevelFor(level)}}
	conn, stop, err := c.openStream(ctx, "/logs", query)
	if err != nil {
		return err
	}
	defer stop()
	for {
		var entry struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
		}
		if err := websocket.JSON.Receive(conn, &entry); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if strings.TrimSpace(entry.Payload) == "" {
			continue
		}
		report(strings.ToLower(entry.Type), entry.Payload)
	}
}

// ConnectionStream subscribes to one-second /connections snapshots.
func (c *Client) ConnectionStream(ctx context.Context, report func(CoreStats)) error {
	conn, stop, err := c.openStream(ctx, "/connections", nil)
	if err != nil {
		return err
	}
	defer stop()
	for {
		var value CoreStats
		if err := websocket.JSON.Receive(conn, &value); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		report(value)
	}
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.secret != "" {
		request.Header.Set("Authorization", "Bearer "+c.secret)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	// Large provider tables and rule sets can exceed the small REST response
	// limit. Decode these directly instead of keeping a second payload copy.
	if response.StatusCode == http.StatusOK && out != nil && (path == "/proxies" || path == "/providers/proxies" || path == "/rules") {
		if err := json.NewDecoder(io.LimitReader(response.Body, 64<<20)).Decode(out); err != nil {
			return response.StatusCode, fmt.Errorf("解析内核响应失败：%w", err)
		}
		return response.StatusCode, nil
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return response.StatusCode, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return response.StatusCode, &APIError{Status: response.StatusCode, Body: strings.TrimSpace(string(payload))}
	}
	if out == nil || len(payload) == 0 {
		return response.StatusCode, nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return response.StatusCode, fmt.Errorf("解析内核响应失败：%w", err)
	}
	return response.StatusCode, nil
}

// APIError is a non-2xx answer from the core.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	message := e.Body
	var decoded struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(e.Body), &decoded) == nil && decoded.Message != "" {
		message = decoded.Message
	}
	if message == "" {
		message = http.StatusText(e.Status)
	}
	return fmt.Sprintf("内核返回 %d：%s", e.Status, message)
}

// Version reports the running core version, e.g. "v1.19.33".
func (c *Client) Version(ctx context.Context) (string, error) {
	var answer struct {
		Version string `json:"version"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/version", nil, &answer); err != nil {
		return "", err
	}
	return answer.Version, nil
}

// CoreConfig is the subset of the live configuration the UI mirrors.
type CoreConfig struct {
	HTTP      int    `json:"port"`
	SOCKS     int    `json:"socks-port"`
	Redir     int    `json:"redir-port"`
	TProxy    int    `json:"tproxy-port"`
	Mode      string `json:"mode"`
	MixedPort int    `json:"mixed-port"`
	AllowLan  bool   `json:"allow-lan"`
	Sniffing  bool   `json:"sniffing"`
	Tun       struct {
		Enable         bool `json:"enable"`
		FileDescriptor int  `json:"file-descriptor"`
	} `json:"tun"`
}

// Configs reads the live configuration.
func (c *Client) Configs(ctx context.Context) (CoreConfig, error) {
	var answer CoreConfig
	_, err := c.do(ctx, http.MethodGet, "/configs", nil, &answer)
	return answer, err
}

// PatchConfigs hot-updates single fields such as the tunnel mode or TUN.
func (c *Client) PatchConfigs(ctx context.Context, patch any) error {
	_, err := c.do(ctx, http.MethodPatch, "/configs", patch, nil)
	return err
}

// ReplaceConfigs makes the core reload a generated configuration file. The
// path has to sit inside the core home directory handed to the process. Force
// recreates the inbound listeners, which is required for a changed mixed-port
// to take effect during a hot reload (mihomo's PUT /configs?force=true).
func (c *Client) ReplaceConfigs(ctx context.Context, path string, force bool) error {
	endpoint := "/configs"
	if force {
		endpoint += "?force=true"
	}
	_, err := c.do(ctx, http.MethodPut, endpoint, map[string]string{"path": path}, nil)
	return err
}

// Apply a candidate configuration without overwriting the last saved file.
func (c *Client) replaceConfigPayload(ctx context.Context, config string) error {
	_, err := c.do(ctx, http.MethodPut, "/configs", map[string]string{"payload": config}, nil)
	return err
}

type DelayRecord struct {
	Delay int       `json:"delay"`
	Time  time.Time `json:"time"`
}

// CoreProxy is one entry of the core proxy table.
type CoreProxy struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Now  string `json:"now"`
	// An automatic group can keep a preference while using a different node.
	TestURL         string                      `json:"testUrl,omitempty"`
	ProviderMembers map[string][]ProviderMember `json:"-"`
	History         []DelayRecord               `json:"history,omitempty"`
	Fixed           string                      `json:"fixed"`
	Hidden          bool                        `json:"hidden"`
	All             []string                    `json:"all"`
	// DialerProxy is the proxy or group this one dials through, if any.
	DialerProxy string `json:"dialer-proxy,omitempty"`
}

// Automatic accepts both configuration and controller type names.
func (p CoreProxy) Automatic() bool {
	return strings.EqualFold(p.Type, "URLTest") || strings.EqualFold(p.Type, "url-test") || strings.EqualFold(p.Type, "Fallback")
}

func (p CoreProxy) Selectable() bool {
	return p.Type == "" && len(p.All) > 0 || strings.EqualFold(p.Type, "Selector") || strings.EqualFold(p.Type, "select") || p.Automatic()
}

// IsGroup includes read-only load balancing groups, which can be picked as
// members of a parent even though they have no single selectable exit.
func (p CoreProxy) IsGroup() bool {
	return (p.Type != "" && p.Selectable()) || strings.EqualFold(p.Type, "LoadBalance") || strings.EqualFold(p.Type, "load-balance")
}

// Proxies lists every proxy the core currently knows.
func (c *Client) Proxies(ctx context.Context) (map[string]CoreProxy, error) {
	var answer struct {
		Proxies map[string]CoreProxy `json:"proxies"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/proxies", nil, &answer); err != nil {
		return nil, err
	}
	return answer.Proxies, nil
}

// Proxy reads a single current member without downloading every group's history.
func (c *Client) Proxy(ctx context.Context, name string) (CoreProxy, error) {
	var p CoreProxy
	_, err := c.do(ctx, http.MethodGet, "/proxies/"+url.PathEscape(name), nil, &p)
	return p, err
}

// Select switches a selector group to the named proxy.
func (c *Client) Select(ctx context.Context, group, name string) error {
	path := "/proxies/" + url.PathEscape(group)
	_, err := c.do(ctx, http.MethodPut, path, map[string]string{"name": name}, nil)
	return err
}

// Unfix lets mihomo resume automatic selection and clears its cached preference.
func (c *Client) Unfix(ctx context.Context, group string) error {
	_, err := c.do(ctx, http.MethodDelete, "/proxies/"+url.PathEscape(group), nil, nil)
	return err
}

// Delay measures the latency of one proxy through the core.
func (c *Client) Delay(ctx context.Context, name, testURL string, timeout time.Duration) (int, error) {
	return c.memberDelay(ctx, "", name, testURL, timeout)
}

func (c *Client) memberDelay(ctx context.Context, provider, name, testURL string, timeout time.Duration) (int, error) {
	query := url.Values{}
	query.Set("url", testURL)
	query.Set("timeout", strconv.FormatInt(timeout.Milliseconds(), 10))
	path := "/proxies/" + url.PathEscape(name) + "/delay?" + query.Encode()
	if provider != "" {
		path = "/providers/proxies/" + url.PathEscape(provider) + "/" + url.PathEscape(name) + "/healthcheck?" + query.Encode()
	}
	var answer struct {
		Delay int `json:"delay"`
	}
	if _, err := c.do(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return -1, err
	}
	if answer.Delay <= 0 {
		return -1, nil
	}
	return answer.Delay, nil
}

// CoreRule is one rule entry of the core's /rules answer.
type CoreRule struct {
	Type    string `json:"type"`
	Payload string `json:"payload"`
	Proxy   string `json:"proxy"`
}

// Rules reads the rules the running core currently has loaded.
func (c *Client) Rules(ctx context.Context) ([]CoreRule, error) {
	var answer struct {
		Rules []CoreRule `json:"rules"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/rules", nil, &answer); err != nil {
		return nil, err
	}
	return answer.Rules, nil
}

// UpdateRuleProvider makes the running core re-download one rule provider
// (PUT /providers/rules/:name). The core fetches and stores the document
// itself, so GClash never parses the rule file.
func (c *Client) UpdateRuleProvider(ctx context.Context, name string) error {
	path := "/providers/rules/" + url.PathEscape(name)
	_, err := c.do(ctx, http.MethodPut, path, nil, nil)
	return err
}

// MemoryValue is one line of the /memory event stream. mihomo only refreshes
// the memory figure there; the value inside /connections always reads zero.
type MemoryValue struct {
	Inuse   uint64 `json:"inuse"`
	OSLimit uint64 `json:"oslimit"`
}

// Memory subscribes to the memory stream and reports values as they arrive.
// mihomo writes one JSON line per second and never ends the response on its
// own, so the caller cancels the context to stop. The first line is always
// zero by design and is skipped.
func (c *Client) Memory(ctx context.Context, report func(MemoryValue)) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/memory", nil)
	if err != nil {
		return err
	}
	if c.secret != "" {
		request.Header.Set("Authorization", "Bearer "+c.secret)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return &APIError{Status: response.StatusCode, Body: "memory stream"}
	}
	decoder := json.NewDecoder(response.Body)
	lines := 0
	for {
		var value MemoryValue
		if err := decoder.Decode(&value); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		lines++
		if lines == 1 && value.Inuse == 0 {
			// mihomo emits a synthetic zero first so dashboards start at 0.
			continue
		}
		report(value)
	}
}

// ConnectionMeta is the metadata block of one connection.
type ConnectionMeta struct {
	Process         string `json:"process"`
	ProcessPath     string `json:"processPath"`
	UID             int    `json:"uid"`
	DNSMode         string `json:"dnsMode"`
	Network         string `json:"network"`
	Type            string `json:"type"`
	InboundName     string `json:"inboundName"`
	SourceIP        string `json:"sourceIP"`
	SourcePort      string `json:"sourcePort"`
	DestinationIP   string `json:"destinationIP"`
	DestinationPort string `json:"destinationPort"`
	Host            string `json:"host"`
	SniffHost       string `json:"sniffHost"`
}

// Match mihomo's RuleHost even when sniffing did not replace the destination.
func (m ConnectionMeta) hostname() string {
	return cmp.Or(m.SniffHost, m.Host)
}

// Address renders the target as host:port, falling back to ip:port.
func (m ConnectionMeta) Address() string {
	host := cmp.Or(m.hostname(), m.DestinationIP)
	if m.DestinationPort == "" {
		return host
	}
	return net.JoinHostPort(host, m.DestinationPort)
}

// Connection is one entry of the /connections snapshot. Only the fields the
// traffic page needs are decoded.
type Connection struct {
	ID          string         `json:"id"`
	Upload      int64          `json:"upload"`
	Download    int64          `json:"download"`
	Start       time.Time      `json:"start"`
	Chains      []string       `json:"chains"`
	Rule        string         `json:"rule"`
	RulePayload string         `json:"rulePayload"`
	Meta        ConnectionMeta `json:"metadata"`
}

// CoreStats is the connection snapshot the overview counters use.
type CoreStats struct {
	DownloadTotal int64        `json:"downloadTotal"`
	UploadTotal   int64        `json:"uploadTotal"`
	Connections   []Connection `json:"connections"`
}

// Stats reads totals, memory and the active connections.
func (c *Client) Stats(ctx context.Context) (CoreStats, error) {
	var answer CoreStats
	_, err := c.do(ctx, http.MethodGet, "/connections", nil, &answer)
	return answer, err
}

// RuleProvider is one entry of the core's /providers/rules table.
type RuleProvider struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Behavior    string `json:"behavior"`
	Format      string `json:"format"`
	VehicleType string `json:"vehicleType"`
	RuleCount   int    `json:"ruleCount"`
	UpdatedAt   string `json:"updatedAt"`
}

// RuleProviders lists the rule providers the running core manages.
func (c *Client) RuleProviders(ctx context.Context) (map[string]RuleProvider, error) {
	var answer struct {
		Providers map[string]RuleProvider `json:"providers"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/providers/rules", nil, &answer); err != nil {
		return nil, err
	}
	return answer.Providers, nil
}

// DNSAnswer is one answer returned by the core DNS resolver. mihomo builds the
// record manually in hub/route/dns.go: only TTL keeps its capital letter.
type DNSAnswer struct {
	Name string `json:"name"`
	Type uint16 `json:"type"`
	TTL  uint32 `json:"TTL"`
	Data string `json:"data"`
}

// QueryDNS resolves a hostname through the running core.
func (c *Client) QueryDNS(ctx context.Context, name, kind string) ([]DNSAnswer, error) {
	query := url.Values{"name": []string{name}, "type": []string{kind}}
	var answer struct {
		Answer []DNSAnswer `json:"Answer"`
	}
	_, err := c.do(ctx, http.MethodGet, "/dns/query?"+query.Encode(), nil, &answer)
	return answer.Answer, err
}

// UpdateGeoData refreshes mihomo's geographic databases.
func (c *Client) UpdateGeoData(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodPost, "/configs/geo", nil, nil)
	return err
}

// CloseConnection terminates one live connection.
func (c *Client) CloseConnection(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/connections/"+url.PathEscape(id), nil, nil)
	return err
}

// CloseAllConnections terminates all live connections.
func (c *Client) CloseAllConnections(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodDelete, "/connections", nil, nil)
	return err
}

// FlushDNSCache clears cached DNS answers.
func (c *Client) FlushDNSCache(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodPost, "/cache/dns/flush", nil, nil)
	return err
}

// FlushFakeIP clears the fake-ip mapping cache.
func (c *Client) FlushFakeIP(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodPost, "/cache/fakeip/flush", nil, nil)
	return err
}

// Ping probes the API and reports whether the core answers.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Version(ctx)
	return err
}
