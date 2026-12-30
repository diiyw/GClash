package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

func parseShareEndpoint(n *Node, body string) error {
	address, query, _ := strings.Cut(body, "?")
	if (n.Type == "vmess" || n.Type == "vless") && !strings.Contains(address, "@") {
		decoded, err := tryBase64(address)
		if err != nil {
			return errors.New("分享链接编码错误")
		}
		if n.Type == "vmess" && strings.HasPrefix(strings.TrimSpace(decoded), "{") {
			return parseVMess(n, decoded)
		}
		// Shadowrocket stores cipher:uuid@host:port in a base64 envelope.
		cipher, rest, ok := strings.Cut(decoded, ":")
		if !ok || !strings.Contains(rest, "@") {
			return errors.New("分享链接缺少 UUID 或地址")
		}
		address = rest
		if n.Type == "vmess" {
			query += "&scy=" + url.QueryEscape(cipher)
		}
	}
	// The slash in an unescaped WireGuard key is not a path delimiter.
	if n.Type == "wg" || n.Type == "wireguard" {
		if i := strings.LastIndexByte(address, '@'); i >= 0 {
			address = strings.ReplaceAll(address[:i], "/", "%2F") + address[i:]
		}
	}
	u, err := url.Parse(n.Type + "://" + address)
	if err != nil {
		return fmt.Errorf("无效的 %s 地址", n.Type)
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return fmt.Errorf("无效的 %s 参数", n.Type)
	}
	if n.Name == "" {
		n.Name = cmp.Or(q.Get("remarks"), q.Get("remark"))
	}
	if n.Type == "vless" || n.Type == "vmess" {
		if u.Port() == "" {
			return errors.New("分享链接缺少端口")
		}
		if q.Get("type") == "" {
			q.Set("type", q.Get("obfs"))
		}
		if q.Get("host") == "" {
			q.Set("host", q.Get("obfsParam"))
		}
	}
	return parseEndpoint(n, u, q)
}

func parseVMess(n *Node, raw string) error {
	var fields map[string]any
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return errors.New("VMess 链接需要 Base64 JSON")
	}
	get := func(key string) string { return stringify(fields[key]) }
	if get("id") == "" {
		return errors.New("VMess 缺少 id")
	}
	if n.Name == "" {
		n.Name = get("ps")
	}
	c := n.Config
	c["server"], c["port"] = get("add"), intValue(fields["port"])
	c["uuid"], c["alterId"], c["cipher"] = get("id"), intValue(fields["aid"]), cmp.Or(get("scy"), "auto")
	q := url.Values{}
	for _, key := range []string{"host", "path", "sni", "alpn", "fp", "allowInsecure", "serviceName"} {
		q.Set(key, get(key))
	}
	q.Set("type", get("net"))
	q.Set("security", get("tls"))
	q.Set("tls", get("tls"))
	q.Set("headerType", get("type"))
	return applyTransport(c, q)
}

func parseSSR(n *Node, body string) error {
	raw, err := tryBase64(body)
	addr, query, _ := strings.Cut(raw, "/?")
	fields := strings.Split(strings.TrimSuffix(addr, "/"), ":")
	last := len(fields) - 1
	if err != nil || last < 5 {
		return errors.New("SSR 链接格式错误")
	}
	passwd, err := tryBase64(fields[last])
	if err != nil {
		return errors.New("SSR 密码编码错误")
	}
	c := n.Config
	c["server"], c["port"] = strings.Trim(strings.Join(fields[:last-4], ":"), "[]"), portNumber(fields[last-4])
	c["protocol"], c["cipher"], c["obfs"], c["password"] = fields[last-3], fields[last-2], fields[last-1], passwd
	q, _ := url.ParseQuery(query)
	for key, target := range map[string]string{"remarks": "name", "obfsparam": "obfs-param", "protoparam": "protocol-param"} {
		if v, err := tryBase64(q.Get(key)); err == nil {
			if target == "name" {
				n.Name = cmp.Or(n.Name, v)
			} else {
				c[target] = v
			}
		}
	}
	return nil
}

func linkBool(v string) bool { return v == "1" || strings.EqualFold(v, "true") }

func applyTransport(c map[string]any, q url.Values) error {
	if q.Get("headerType") == "http" {
		q.Set("type", "http")
	}
	switch q.Get("type") {
	case "websocket", "sw":
		q.Set("type", "ws")
	case "wss":
		q.Set("type", "ws")
		q.Set("tls", "1")
	}
	applyQuery(c, q)
	if name, ok := c["sni"]; ok {
		c["servername"] = name
		delete(c, "sni")
	}
	if security := q.Get("security"); security == "tls" || security == "reality" || linkBool(q.Get("tls")) {
		c["tls"] = true
		if security == "reality" {
			key := q.Get("pbk")
			if key == "" {
				return errors.New("REALITY 缺少公钥 pbk")
			}
			c["reality-opts"] = map[string]any{"public-key": key, "short-id": q.Get("sid")}
			c["client-fingerprint"] = cmp.Or(q.Get("fp"), "chrome")
		}
	}
	switch q.Get("type") {
	case "", "tcp", "ws", "grpc":
	case "http":
		c["network"] = "http"
		opts := map[string]any{"path": []string{cmp.Or(q.Get("path"), "/")}}
		if host := q.Get("host"); host != "" {
			opts["headers"] = map[string]any{"Host": strings.Split(host, ",")}
		}
		c["http-opts"] = opts
	case "xhttp":
		c["network"] = "xhttp"
		opts := map[string]any{}
		for _, key := range []string{"path", "mode", "host"} {
			if v := q.Get(key); v != "" {
				opts[key] = v
			}
		}
		c["xhttp-opts"] = opts
	case "h2":
		c["network"] = "h2"
		c["h2-opts"] = map[string]any{"path": cmp.Or(q.Get("path"), "/"), "host": strings.Split(q.Get("host"), ",")}
	case "httpupgrade":
		c["network"] = "ws"
		c["ws-opts"] = map[string]any{"v2ray-http-upgrade": true, "path": q.Get("path"), "headers": map[string]any{"Host": q.Get("host")}}
	default:
		return fmt.Errorf("不支持的传输方式 %s", q.Get("type"))
	}
	return nil
}

func parseEndpoint(n *Node, u *url.URL, q url.Values) error {
	c := n.Config
	user := u.User.Username()
	pass, hasPass := u.User.Password()
	auth := user
	if hasPass {
		auth += ":" + pass
	}
	c["server"], c["port"] = u.Hostname(), portNumber(cmp.Or(u.Port(), "443"))
	c["udp"] = !q.Has("udp") || linkBool(q.Get("udp"))
	if n.Type != "vmess" && n.Type != "vless" {
		applyQuery(c, q)
	}
	put := func(key string, v string) {
		if v != "" {
			c[key] = v
		}
	}
	switch n.Type {
	case "vless", "vmess":
		if user == "" {
			return errors.New("缺少 UUID")
		}
		c["uuid"] = user
		if n.Type == "vmess" {
			c["cipher"] = cmp.Or(q.Get("scy"), "auto")
			c["alterId"] = portNumber(q.Get("aid"))
		} else {
			put("flow", q.Get("flow"))
			if enc := q.Get("encryption"); enc != "none" {
				put("encryption", enc)
			}
		}
		return applyTransport(c, q)
	case "hysteria", "hy":
		n.Type = "hysteria"
		put("auth-str", cmp.Or(q.Get("auth"), auth))
		put("protocol", cmp.Or(q.Get("protocol"), "udp"))
		put("up", cmp.Or(q.Get("upmbps"), q.Get("up")))
		put("down", cmp.Or(q.Get("downmbps"), q.Get("down")))
		put("ports", q.Get("mport"))
		put("obfs", cmp.Or(q.Get("obfsParam"), q.Get("obfs")))
	case "hy2", "hysteria2":
		n.Type = "hysteria2"
		if auth == "" {
			return errors.New("Hysteria2 缺少密码")
		}
		c["password"] = auth
		for _, key := range []string{"obfs", "obfs-password", "up", "down", "ports"} {
			put(key, q.Get(key))
		}
		put("ports", q.Get("mport"))
		if c["obfs"] == "none" {
			delete(c, "obfs")
		}
		if linkBool(q.Get("fastopen")) {
			c["tfo"] = true
		}
		put("fingerprint", q.Get("pinSHA256"))
	case "anytls", "trojan":
		if auth == "" {
			return errors.New("缺少密码")
		}
		c["password"] = auth
	case "tuic":
		if user == "" || pass == "" {
			return errors.New("TUIC 需要 UUID 和密码")
		}
		c["uuid"], c["password"] = user, pass
		put("congestion-controller", cmp.Or(q.Get("congestion_control"), q.Get("congestion-controller")))
		put("udp-relay-mode", cmp.Or(q.Get("udp_relay_mode"), q.Get("udp-relay-mode")))
		for _, key := range []string{"reduce-rtt", "disable-sni", "fast-open"} {
			if q.Has(key) {
				c[key] = linkBool(q.Get(key))
			}
		}
	case "wg", "wireguard":
		n.Type = "wireguard"
		return parseWireGuard(c, auth, q)
	}
	return nil
}

func parseWireGuard(c map[string]any, private string, q url.Values) error {
	public := cmp.Or(q.Get("publickey"), q.Get("public-key"), q.Get("publicKey"))
	if private == "" || public == "" {
		return errors.New("WireGuard 缺少密钥")
	}
	c["private-key"], c["public-key"] = private, strings.ReplaceAll(public, " ", "+")
	for addr := range strings.SplitSeq(cmp.Or(q.Get("address"), q.Get("ip")), ",") {
		host, _, _ := strings.Cut(strings.TrimSpace(addr), "/")
		ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
		if err != nil {
			return errors.New("WireGuard 地址无效")
		}
		if ip.Is4() {
			c["ip"] = ip.String()
		} else {
			c["ipv6"] = ip.String()
		}
	}
	for _, key := range []string{"allowed-ips", "dns"} {
		if v := q.Get(key); v != "" {
			c[key] = strings.Split(v, ",")
		}
	}
	if v := q.Get("pre-shared-key"); v != "" {
		c["pre-shared-key"] = strings.ReplaceAll(v, " ", "+")
	}
	if mtu := portNumber(q.Get("mtu")); mtu > 0 {
		c["mtu"] = mtu
	}
	if raw := q.Get("reserved"); raw != "" {
		var bytes []int
		for item := range strings.SplitSeq(raw, ",") {
			b, err := strconv.ParseUint(strings.TrimSpace(item), 10, 8)
			if err != nil {
				return errors.New("WireGuard reserved 无效")
			}
			bytes = append(bytes, int(b))
		}
		if len(bytes) != 3 {
			return errors.New("WireGuard reserved 需要三个字节")
		}
		c["reserved"] = bytes
	}
	return nil
}
