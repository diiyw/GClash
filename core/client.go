package core

import (
	"bytes"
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
	Mode      string `json:"mode"`
	MixedPort int    `json:"mixed-port"`
	Tun       struct {
		Enable bool `json:"enable"`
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
// path has to sit inside the core home directory handed to the process.
func (c *Client) ReplaceConfigs(ctx context.Context, path string) error {
	_, err := c.do(ctx, http.MethodPut, "/configs", map[string]string{"path": path}, nil)
	return err
}

// CoreProxy is one entry of the core proxy table.
type CoreProxy struct {
	Name string   `json:"name"`
	Type string   `json:"type"`
	Now  string   `json:"now"`
	All  []string `json:"all"`
	// DialerProxy is the proxy or group this one dials through, if any.
	DialerProxy string `json:"dialer-proxy,omitempty"`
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

// Select switches a selector group to the named proxy.
func (c *Client) Select(ctx context.Context, group, name string) error {
	path := "/proxies/" + url.PathEscape(group)
	_, err := c.do(ctx, http.MethodPut, path, map[string]string{"name": name}, nil)
	return err
}

// Delay measures the latency of one proxy through the core.
func (c *Client) Delay(ctx context.Context, name, testURL string, timeout time.Duration) (int, error) {
	query := url.Values{}
	query.Set("url", testURL)
	query.Set("timeout", strconv.FormatInt(timeout.Milliseconds(), 10))
	path := "/proxies/" + url.PathEscape(name) + "/delay?" + query.Encode()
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
	Network         string `json:"network"`
	SourceIP        string `json:"sourceIP"`
	SourcePort      string `json:"sourcePort"`
	DestinationIP   string `json:"destinationIP"`
	DestinationPort string `json:"destinationPort"`
	Host            string `json:"host"`
}

// Address renders the target as host:port, falling back to ip:port.
func (m ConnectionMeta) Address() string {
	host := m.Host
	if host == "" {
		host = m.DestinationIP
	}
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

// Ping probes the API and reports whether the core answers.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Version(ctx)
	return err
}
