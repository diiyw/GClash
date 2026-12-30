package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gclash/core"
	"gclash/internal/emoji"
)

var toolTitles = map[string]string{
	"chain": "链式代理", "providers": "代理提供者", "ports": "独立端口与网卡", "pac": "PAC 与系统代理守护", "checks": "出口与解锁检测", "report": "运行诊断", "columns": "连接管理", "desktop": "桌面与语言", "dav": "WebDAV 备份与恢复",
}

type toolDialog struct {
	page, confirm string
	closing       bool
	fields        map[string]string
	chain         core.ProxyChain
	nodes         []core.Node
	targets       []string
	providers     []core.ProviderStatus
	cancel        context.CancelFunc
	result        chan toolResult
}

type toolResult struct {
	output, text, message   string
	providers               []core.ProviderStatus
	files                   []string
	saved, restored, listed bool
	err                     error
}

func (m *Mod) toolInput(id, v string) {
	m.tools.fields[id] = v
	m.resetInput(id+"-slot", id, "")
	field, _ := m.document.FindByID(id)
	if id == "net-pac-script" {
		field.SetText(v)
	} else {
		field.SetAttribute("value", v)
	}
}

func (m *Mod) toolSelect(id string, values []string, selected string) {
	node, _ := m.document.FindByID(id)
	pos := max(0, slices.Index(values, selected))
	node.SetSelectedIndex(pos)
	if len(values) > 0 {
		m.tools.fields[id] = values[pos]
	} else {
		m.tools.fields[id] = ""
	}
}

func (m *Mod) toolChoices(id string, values, labels []string, current string) {
	node, _ := m.document.FindByID(id)
	node.Clear()
	for i, value := range values {
		opt := m.templates["dialog-option-template"].Clone()
		opt.RemoveAttribute("id")
		opt.SetAttribute("value", value)
		opt.SetText(emoji.Display(labels[i]))
		node.Append(opt)
	}
	m.toolSelect(id, values, current)
}

func (m *Mod) toolToggle(id string, on bool) {
	val := "0"
	if on {
		val = "1"
	}
	m.toolSelect(id, []string{"0", "1"}, val)
}

func (m *Mod) openTool(page string) {
	m.tools = toolDialog{page: page, fields: map[string]string{}}
	for key := range toolTitles {
		m.hideControl("tools-"+key, key != page)
	}
	m.setPageStatus("tools-title", toolTitles[page])
	m.setPageStatus("tools-status", "")
	m.hideControl("tools-save", page == "checks" || page == "providers" || page == "report")
	m.setPageStatus("tools-save", "保存并应用")
	m.hideControl("tools-dialog", false)
	s := m.store.SettingsSnapshot()
	n, d := s.Network, s.Desktop
	switch page {
	case "chain":
		m.tools.chain = s.Chain
		state := m.store.NodeSnapshot()
		enabled := map[string]bool{"": true}
		for _, sub := range state.Subscriptions {
			enabled[sub.ID] = sub.Enabled
		}
		var ids, names []string
		for _, node := range state.Nodes {
			if enabled[node.SubID] && node.Type != "direct" && node.Type != "reject" && node.Type != "dns" {
				ids = append(ids, node.ID)
				names = append(names, node.Name+" · "+node.Type)
				m.tools.nodes = append(m.tools.nodes, node)
			}
		}
		m.toolChoices("chain-choice", ids, names, "")
		m.setPageStatus("tools-save", "连接链路")
		m.renderChain()
	case "providers":
		m.setPageStatus("provider-output", "")
		m.toolClick("provider-list")
	case "checks":
		m.setPageStatus("check-output", "")
	case "report":
		m.toolClick("report-state")
	case "columns":
		labels := make([]string, len(columnKeys))
		for i, key := range columnKeys {
			labels[i] = m.tr(columnNames[key])
		}
		for i, v := range columns(d) {
			m.toolChoices("col-"+strconv.Itoa(i), columnKeys, labels, v)
		}
		m.setPageStatus("connections-close", "关闭筛选结果")
	case "ports":
		for id, p := range map[string]int{"net-http": n.HTTP, "net-socks": n.SOCKS, "net-redir": n.Redir, "net-tproxy": n.TProxy} {
			m.toolInput(id, strconv.Itoa(p))
			node, _ := m.document.FindByID(id)
			setDisabled(node, (id == "net-tproxy" && runtime.GOOS != "linux") || (id == "net-redir" && runtime.GOOS == "windows"))
		}
		values, labels := []string{""}, []string{m.tr("自动选择")}
		if list, err := net.Interfaces(); err == nil {
			for _, iface := range list {
				values = append(values, iface.Name)
				labels = append(labels, iface.Name)
			}
		}
		m.toolChoices("net-interface", values, labels, n.Interface)
	case "pac":
		m.toolInput("net-host", cmp.Or(n.Host, "127.0.0.1"))
		m.toolInput("net-pac-script", cmp.Or(n.Script, core.DefaultPAC))
		m.toolToggle("net-mode", n.PAC)
		m.toolToggle("net-guard", n.Guard)
	case "desktop":
		m.toolSelect("desk-language", []string{"zh", "en"}, d.Language)
		m.toolSelect("desk-accent", []string{"blue", "jade", "violet"}, d.Accent)
		m.toolToggle("desk-silent", d.Silent)
		m.toolToggle("desk-speed", d.TraySpeed)
		m.toolToggle("desk-hotkeys", d.Hotkeys)
	case "dav":
		dav := m.store.WebDAV()
		for k, v := range map[string]string{"dav-url": dav.URL, "dav-user": dav.User, "dav-password": dav.Password, "dav-key": dav.Passphrase, "dav-hours": strconv.Itoa(dav.Hours)} {
			m.toolInput(k, v)
		}
		m.toolChoices("dav-files", nil, nil, "")
		m.setPageStatus("tools-save", "保存连接设置")
	}
}

func (m *Mod) closeTool() {
	for _, id := range []string{"dav-key", "dav-password", "dav-user", "dav-url", "net-pac-script"} {
		if _, ok := m.tools.fields[id]; ok {
			m.resetInput(id+"-slot", id, "")
		}
	}
	m.setPageStatus("report-output", "")
	m.setPageStatus("check-output", "")
	m.hideControl("tools-dialog", true)
	m.tools = toolDialog{}
}

func (m *Mod) renderChain() {
	list, _ := m.document.FindByID("chain-list")
	list.Clear()
	template, _ := m.document.FindByID("chain-template")
	for i, hop := range m.tools.chain.Hops {
		name := "节点不可用"
		for _, node := range m.tools.nodes {
			if node.ChainHop() == hop {
				name = node.Name
				break
			}
		}
		row := template.Clone()
		row.RemoveAttribute("id")
		label, _ := row.FindByID("step-name")
		label.SetText(emoji.Display(fmt.Sprintf("%d   %s", i+1, name)))
		label.RemoveAttribute("id")
		for _, action := range []string{"up", "down", "remove"} {
			btn, _ := row.FindByID("step-" + action)
			btn.SetAttribute("id", "step-"+action+"-"+strconv.Itoa(i))
			setDisabled(btn, action == "up" && i == 0 || action == "down" && i == len(m.tools.chain.Hops)-1)
		}
		list.Append(row)
	}
	m.hideControl("chain-stop", !m.tools.chain.Enabled)
	if m.tools.chain.Enabled {
		m.setPageStatus("tools-status", "链路已连接，修改顺序后需重新连接")
	} else {
		m.setPageStatus("tools-status", "尚未连接")
	}
}

func (m *Mod) editChain(id string) {
	hops := m.tools.chain.Hops
	if id == "chain-add" {
		for _, node := range m.tools.nodes {
			if node.ID != m.tools.fields["chain-choice"] {
				continue
			}
			if slices.Contains(hops, node.ChainHop()) {
				m.setPageStatus("tools-status", "节点已在链路中")
				return
			}
			hops = append(hops, node.ChainHop())
			break
		}
	} else {
		action, raw, _ := strings.Cut(strings.TrimPrefix(id, "step-"), "-")
		i, err := strconv.Atoi(raw)
		if err != nil || i < 0 || i >= len(hops) {
			return
		}
		switch action {
		case "up":
			if i > 0 {
				hops[i], hops[i-1] = hops[i-1], hops[i]
			}
		case "down":
			if i+1 < len(hops) {
				hops[i], hops[i+1] = hops[i+1], hops[i]
			}
		case "remove":
			hops = slices.Delete(hops, i, i+1)
		}
	}
	m.tools.chain.Hops = hops
	m.renderChain()
}

func (m *Mod) showProvider() {
	for _, p := range m.tools.providers {
		if p.ID != m.tools.fields["provider-choice"] {
			continue
		}
		when := "—"
		if !p.Updated.IsZero() {
			when = p.Updated.Local().Format("2006-01-02 15:04:05")
		}
		details := fmt.Sprintf("%s  ·  %s  ·  %d %s\n%s  %s\n", p.Profile, p.Vehicle, p.Nodes, m.tr("节点"), m.tr("更新时间"), when)
		if p.Checked > 0 {
			details += fmt.Sprintf("%s  %d / %d\n", m.tr("内核报告可用"), p.Alive, p.Checked)
		}
		if p.Quota.Total > 0 {
			details += fmt.Sprintf("%s  %s / %s\n", m.tr("已用流量"), formatQuotaBytes(p.Quota.Upload+p.Quota.Download), formatQuotaBytes(p.Quota.Total))
		}
		if p.Quota.Expire > 0 {
			details += m.tr("到期日") + "  " + time.Unix(p.Quota.Expire, 0).Format("2006-01-02") + "\n"
		}
		m.setPageStatus("provider-output", details+"\n"+strings.Join(p.Members, "\n"))
		btn, _ := m.document.FindByID("provider-refresh")
		setDisabled(btn, !strings.EqualFold(p.Vehicle, "http"))
		return
	}
	btn, _ := m.document.FindByID("provider-refresh")
	setDisabled(btn, true)
	m.setPageStatus("provider-output", "没有代理提供者")
}

func (m *Mod) toolClick(id string) {
	t := &m.tools
	if id == "tools-close" || id == "tools-cancel" {
		if t.cancel != nil {
			// A config commit may already be in progress. Always consume its result.
			t.closing = true
			t.cancel()
			m.setPageStatus("tools-status", "等待操作结束…")
			return
		}
		m.closeTool()
		return
	}
	if t.result != nil {
		return
	}
	if id == "chain-add" || strings.HasPrefix(id, "step-") {
		m.editChain(id)
		return
	}
	if id == "pac-reset" {
		m.toolInput("net-pac-script", core.DefaultPAC)
		return
	}
	if id == "tools-save" {
		if err := m.saveTool(); err != nil {
			m.setPageStatus("tools-status", err.Error())
		}
		return
	}
	f := t.fields
	engine := m.engine
	switch id {
	case "chain-stop":
		chain := m.store.SettingsSnapshot().Chain
		chain.Enabled = false
		m.applyTool(func() error { return engine.SetChain(chain) })
	case "report-state", "report-config", "check-start":
		m.runTool(func(ctx context.Context) (r toolResult) {
			r.output = "report-output"
			switch id {
			case "check-start":
				r.output = "check-output"
				r.text, r.err = engine.CheckExit(ctx)
			case "report-config":
				r.text, r.err = engine.ConfigPreview()
			case "report-state":
				r.text = engine.DiagnosticReport(ctx)
			}
			return
		})
	case "provider-list", "provider-refresh", "provider-all":
		target := f["provider-choice"]
		if id == "provider-refresh" && target == "" {
			return
		}
		if id == "provider-all" {
			target = ""
		}
		m.runTool(func(ctx context.Context) (r toolResult) {
			if id != "provider-list" {
				r.err = engine.UpdateProxyProviders(ctx, target)
			}
			rows, err := engine.ProxyProviders(ctx)
			r.providers = rows
			r.err = errors.Join(r.err, err)
			return
		})
	case "dav-upload", "dav-list", "dav-restore":
		dav, err := m.davDraft()
		if err != nil {
			m.setPageStatus("tools-status", err.Error())
			return
		}
		file := f["dav-files"]
		if id == "dav-restore" {
			if file == "" {
				m.setPageStatus("tools-status", "请先选择历史备份")
				return
			}
			if t.confirm != file {
				t.confirm = file
				m.setPageStatus("tools-status", "再次点击恢复将替换当前配置，恢复前会自动备份")
				return
			}
		}
		store := m.store
		if id == "dav-list" {
			m.toolChoices("dav-files", nil, nil, "")
		}
		m.runTool(func(ctx context.Context) (r toolResult) {
			switch id {
			case "dav-upload":
				r.message, r.err = dav.Upload(ctx, store)
			case "dav-list":
				r.listed = true
				r.files, r.err = dav.List(ctx)
				if len(r.files) == 0 {
					r.message = "没有历史备份"
				}
			case "dav-restore":
				r.err = dav.Restore(ctx, file, engine)
				r.restored = true
			}
			return
		})
	case "connections-close":
		if strings.TrimSpace(m.trafficQuery) == "" {
			m.setPageStatus("tools-status", "请先在网络页输入筛选条件")
			return
		}
		ids := []string{}
		for _, row := range m.trafficTable.records {
			if !row.Closed && row.ID != "" {
				ids = append(ids, row.ID)
			}
		}
		if len(ids) == 0 {
			t.confirm = ""
			t.targets = nil
			m.setPageStatus("tools-status", "没有匹配的活动连接")
			return
		}
		if t.confirm != id {
			t.confirm = id
			t.targets = ids
			m.setPageStatus("tools-status", fmt.Sprintf(m.tr("再次点击将关闭这 %d 条活动连接"), len(ids)))
			return
		}
		ids = t.targets
		m.runTool(func(ctx context.Context) (r toolResult) {
			client := engine.Client()
			if client == nil || !engine.Enabled || !engine.ProcessAlive() {
				r.err = errors.New("内核未运行")
				return
			}
			for _, conn := range ids {
				if err := client.CloseConnection(ctx, conn); err != nil {
					if api, ok := errors.AsType[*core.APIError](err); ok && api.Status == 404 {
						continue
					}
					r.err = errors.Join(r.err, err)
					if ctx.Err() != nil {
						return
					}
				}
			}
			r.message = "已关闭筛选出的活动连接"
			r.saved = true
			return
		})
	}
}

func (m *Mod) davDraft() (core.WebDAV, error) {
	f := m.tools.fields
	hours, err := strconv.Atoi(strings.TrimSpace(f["dav-hours"]))
	if err != nil {
		return core.WebDAV{}, errors.New("请输入有效的小时数")
	}
	return core.WebDAV{URL: strings.TrimSpace(f["dav-url"]), User: f["dav-user"], Password: f["dav-password"], Passphrase: f["dav-key"], Hours: hours}, nil
}

func (m *Mod) saveTool() error {
	t := &m.tools
	f := t.fields
	engine := m.engine
	switch t.page {
	case "chain":
		chain := t.chain
		chain.Hops = slices.Clone(chain.Hops)
		chain.Enabled = true
		m.applyTool(func() error { return engine.SetChain(chain) })
	case "ports", "pac":
		page := t.page
		var ports [4]int
		if page == "ports" {
			for i, id := range []string{"net-http", "net-socks", "net-redir", "net-tproxy"} {
				v, err := strconv.Atoi(strings.TrimSpace(f[id]))
				if err != nil || v < 0 || v > 65535 {
					return errors.New("端口应为 0 到 65535 的整数")
				}
				ports[i] = v
			}
		}
		host, script, iface := strings.TrimSpace(f["net-host"]), f["net-pac-script"], f["net-interface"]
		pac, guard := f["net-mode"] == "1", f["net-guard"] == "1"
		if script == core.DefaultPAC {
			script = ""
		}
		m.applyTool(func() error {
			return engine.EditSettings(func(s *core.Settings) {
				if page == "ports" {
					s.Network.HTTP, s.Network.SOCKS, s.Network.Redir, s.Network.TProxy = ports[0], ports[1], ports[2], ports[3]
					s.Network.Interface = iface
				} else {
					s.Network.Host, s.Network.Script, s.Network.PAC, s.Network.Guard = host, script, pac, guard
				}
			})
		})
	case "dav":
		dav, err := m.davDraft()
		if strings.TrimSpace(f["dav-url"]) == "" {
			dav, err = core.WebDAV{}, nil
		}
		if err != nil {
			return err
		}
		if err = m.store.SaveWebDAV(dav); err != nil {
			return err
		}
		m.closeTool()
		m.setStatus("已保存 WebDAV 设置")
	case "desktop", "columns":
		old := m.store.SettingsSnapshot().Desktop
		d := old
		if t.page == "columns" {
			for i := range d.Columns {
				d.Columns[i] = f["col-"+strconv.Itoa(i)]
			}
		} else {
			d.Accent, d.Language = f["desk-accent"], f["desk-language"]
			d.Silent, d.TraySpeed, d.Hotkeys = f["desk-silent"] == "1", f["desk-speed"] == "1", f["desk-hotkeys"] == "1"
		}
		configure := m.session.ConfigureHotkeys
		if configure != nil && old.Hotkeys != d.Hotkeys {
			if err := configure(d.Hotkeys); err != nil {
				return err
			}
		}
		if err := m.store.Update(func(s *core.State) error { s.Settings.Desktop = d; return nil }); err != nil {
			if configure != nil {
				_ = configure(old.Hotkeys)
			}
			return err
		}
		m.settings.Desktop = d
		m.closeTool()
		m.engine.NotifyProxyChange()
		m.renderTheme()
		m.localize()
		m.renderCounters()
		m.refreshStatus()
		if m.currentView == "traffic" {
			m.renderTraffic()
		}
	}
	return nil
}

func (m *Mod) applyTool(fn func() error) {
	m.runTool(func(ctx context.Context) toolResult { return toolResult{saved: true, err: fn()} })
}

func (m *Mod) runTool(fn func(context.Context) toolResult) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	ch := make(chan toolResult, 1)
	m.tools.cancel, m.tools.result = cancel, ch
	m.tools.confirm = ""
	m.setPageStatus("tools-status", "处理中…")
	wake := m.wakeTun
	go func() {
		defer cancel()
		ch <- fn(ctx)
		if wake != nil {
			wake()
		}
	}()
}

func (m *Mod) finishTool() {
	select {
	case r := <-m.tools.result:
		m.tools.result, m.tools.cancel = nil, nil
		if m.tools.closing && !r.saved && !r.restored {
			m.closeTool()
			return
		}
		if r.output != "" {
			m.setPageStatus(r.output, r.text)
		}
		if m.tools.page == "providers" {
			m.tools.providers = r.providers
			var ids, names []string
			for _, p := range r.providers {
				ids = append(ids, p.ID)
				names = append(names, p.Name+" · "+p.Profile)
			}
			m.toolChoices("provider-choice", ids, names, m.tools.fields["provider-choice"])
			m.showProvider()
			m.renderAll()
		}
		if r.listed {
			m.toolChoices("dav-files", r.files, r.files, "")
		}
		if r.err != nil {
			m.setPageStatus("tools-status", r.err.Error())
			return
		}
		if r.saved || r.restored {
			m.closeTool()
			if r.restored {
				m.restoreProfileRoot()
				m.applySettingsDraft(m.settings)
				m.restoreUI()
				m.renderSettingsForm()
			}
			m.renderAll()
			if m.currentView == "traffic" {
				m.renderTraffic()
			}
			m.setStatus(cmp.Or(r.message, "配置已保存并应用"))
			return
		}
		m.setPageStatus("tools-status", r.message)
	default:
	}
}
