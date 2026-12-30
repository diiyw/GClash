package core

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type NetworkOptions struct {
	HTTP      int    `json:"http,omitempty"`
	SOCKS     int    `json:"socks,omitempty"`
	Redir     int    `json:"redir,omitempty"`
	TProxy    int    `json:"tproxy,omitempty"`
	Interface string `json:"interface,omitempty"`
	Host      string `json:"host,omitempty"`
	PAC       bool   `json:"pac,omitempty"`
	Script    string `json:"script,omitempty"`
	Guard     bool   `json:"guard,omitempty"`
}

func (n NetworkOptions) ports() [4]int { return [4]int{n.HTTP, n.SOCKS, n.Redir, n.TProxy} }
func (s Settings) ProxyAddress() string {
	return net.JoinHostPort(cmp.Or(s.Network.Host, "127.0.0.1"), strconv.Itoa(s.MixedPort))
}

var proxyHost = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)

func (s Settings) writeNetwork(b *strings.Builder, bridge *tunBridge) error {
	n := s.Network
	if n.Host != "" && !proxyHost.MatchString(n.Host) && net.ParseIP(n.Host) == nil {
		return errors.New("系统代理主机应为主机名或 IP，不含端口")
	}
	if n.PAC && n.Script != "" && !strings.Contains(n.Script, "FindProxyForURL") {
		return errors.New("PAC 需要 FindProxyForURL 函数")
	}
	if n.Redir != 0 && runtime.GOOS == "windows" || n.TProxy != 0 && runtime.GOOS != "linux" {
		return errors.New("本平台不支持指定的透明代理端口")
	}
	used := map[int]bool{s.MixedPort: true}
	if _, raw, err := net.SplitHostPort(s.Controller); err == nil {
		p, _ := strconv.Atoi(raw)
		used[p] = true
	}
	if bridge != nil {
		used[int(bridge.DNS)] = true
		used[int(bridge.SOCKS)] = true
	}
	for i, p := range n.ports() {
		if p == 0 {
			continue
		}
		if p < 1 || p > 65535 || used[p] {
			return fmt.Errorf("端口 %d 无效或重复", p)
		}
		used[p] = true
		fmt.Fprintf(b, "%s: %d\n", []string{"port", "socks-port", "redir-port", "tproxy-port"}[i], p)
	}
	if n.Interface != "" {
		if _, err := net.InterfaceByName(n.Interface); err != nil {
			return fmt.Errorf("出口网卡 %q 不可用", n.Interface)
		}
		fmt.Fprintf(b, "interface-name: %q\n", n.Interface)
	}
	return nil
}

const DefaultPAC = `function FindProxyForURL(url, host) {
  if (isPlainHostName(host) || dnsDomainIs(host, ".local") ||
      host == "localhost" || host == "::1" || host == "[::1]" ||
      /^(127|10|192\.168|169\.254|172\.(1[6-9]|2[0-9]|3[01]))\.[0-9.]+$/.test(host))
    return "DIRECT";
  return "PROXY {{proxy}}";
}`

type pacServer struct {
	server          *http.Server
	address, script string
}

func startPAC(settings Settings) (*pacServer, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	path := "/" + rand.Text() + ".pac"
	script := strings.ReplaceAll(cmp.Or(settings.Network.Script, DefaultPAC), "{{proxy}}", settings.ProxyAddress())
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(script))
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second}
	go server.Serve(ln)
	return &pacServer{server, "http://" + ln.Addr().String() + path, script}, nil
}

func (s *sysProxyState) stopPAC() {
	if s.pac != nil {
		_ = s.pac.server.Close()
		s.pac = nil
	}
}

func (s *sysProxyState) enablePAC(settings Settings) error {
	script := strings.ReplaceAll(cmp.Or(settings.Network.Script, DefaultPAC), "{{proxy}}", settings.ProxyAddress())
	next := s.pac
	if next == nil || next.script != script {
		var err error
		next, err = startPAC(settings)
		if err != nil {
			return err
		}
	}
	if err := s.setPAC(next.address); err != nil {
		if next != s.pac {
			_ = next.server.Close()
		}
		if s.pac != nil {
			_ = s.setPAC(s.pac.address)
		} else {
			_ = s.clearPAC(next.address)
		}
		return err
	}
	if next != s.pac {
		s.stopPAC()
		s.pac = next
	}
	s.installed.AutoConfig = next.address
	return s.record(true, "", 0, "")
}

// Check while the app is in the tray too. Never resurrect a proxy after
// shutdown or while the configured core is unavailable.
func (e *Engine) GuardSystemProxy() {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if e.lifecycle.Err() != nil || !e.Enabled || !e.ProcessAlive() {
		return
	}
	settings := e.store.SettingsSnapshot()
	if !settings.SystemProxy || !settings.Network.Guard {
		return
	}
	var ok bool
	var err error
	if e.proxy.enabled() {
		ok, err = e.proxy.matchesProxy()
	}
	if err == nil && !ok {
		err = e.applySystemProxy(settings)
		if err == nil {
			e.Log("info", "已恢复系统代理设置")
		}
	}
	if err != nil {
		e.Log("error", "系统代理守护：%v", err)
	}
}
