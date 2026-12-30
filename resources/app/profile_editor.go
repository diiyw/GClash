package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"gclash/core"

	"github.com/onix-engine/onix/window"
	"github.com/onix-engine/onix/window/filedialog"
)

func init() { filedialog.Register() }

type profileEditor struct {
	mode, id string
	moving   bool
	fields   map[string]string
	result   chan error
	cancel   context.CancelFunc
}

func (m *Mod) hideControl(id string, hide bool) {
	if node, ok := m.document.FindByID(id); ok {
		node.SetHidden(hide)
	}
}

func (m *Mod) profileField(id, value, placeholder string) {
	m.profile.fields[id] = value
	m.resetInput(id+"-slot", id, placeholder)
	node, _ := m.document.FindByID(id)
	if id == "profile-yaml" {
		node.SetText(value)
	} else {
		node.SetAttribute("value", value)
	}
}

func (m *Mod) editSubscription(index int, override bool) {
	subs := m.store.SubscriptionSummaries()
	if index < 0 || index >= len(subs) {
		return
	}
	sub := subs[index]
	mode := "remote"
	if override {
		mode = "override"
	} else if sub.URL == "" {
		mode = "local"
	}
	m.openProfile(mode, sub.ID, nil)
}

func (m *Mod) openProfile(mode, id string, patch *core.Overrides) {
	sub := core.Subscription{Interval: 24, URL: m.draftSubURL}
	position, count := -1, 0
	if id != "" {
		sub, position, count = m.store.SubscriptionForEdit(id)
		if position < 0 {
			m.setStatus("订阅已删除")
			return
		}
	}
	f := map[string]string{}
	m.profile = profileEditor{mode: mode, id: id, fields: f}
	override := mode == "override"
	m.hideControl("profile-meta", override)
	m.hideControl("profile-remote", mode != "remote")
	m.hideControl("profile-yaml-panel", mode == "remote")
	m.hideControl("profile-browse", mode != "local")
	m.hideControl("profile-example", !override)
	m.hideControl("profile-up", override || position <= 0)
	m.hideControl("profile-down", override || position < 0 || position >= count-1)
	title := "添加远程订阅"
	if id != "" {
		title = "编辑订阅"
	}
	text := ""
	hint := "导入副本，也可直接粘贴内容"
	if override {
		title = "全局网络覆写"
		hint = "全局优先，清空并保存可取消覆写"
		if id != "" {
			title = "订阅覆写 · " + sub.Name
			hint = "使用订阅原名，清空并保存可恢复原配置"
			text = sub.Overrides.YAML()
		} else {
			text = m.store.SettingsSnapshot().Overrides.YAML()
		}
		if patch != nil {
			text = patch.YAML()
		}
	} else {
		m.profileField("profile-name", sub.Name, "留空自动命名")
		m.profileField("profile-desc", sub.Description, "可选")
		if mode == "local" {
			if id == "" {
				title = "导入订阅"
			}
			text = sub.LocalYAML
		} else {
			m.profileField("profile-url", sub.URL, "https://example.com/sub")
			m.profileField("profile-ua", sub.UserAgent, "GClash/1.0 (mihomo)")
			m.profileField("profile-interval", strconv.Itoa(sub.UpdateMinutes()), "1440")
			m.profileField("profile-timeout", strconv.Itoa(int(sub.FetchTimeout().Seconds())), "30")
			follow, _ := m.document.FindByID("profile-follow")
			follow.SetSelectedIndex(0)
			f["profile-follow"] = "fixed"
			if sub.FollowInterval {
				follow.SetSelectedIndex(1)
				f["profile-follow"] = "server"
			}
			route, _ := m.document.FindByID("profile-route")
			if sub.UseProxy && sub.DownloadMode == "" {
				sub.DownloadMode = "proxy"
			}
			route.SetSelectedIndex(map[string]int{"direct": 1, "proxy": 2}[sub.DownloadMode])
			f["profile-route"] = sub.DownloadMode
			info := sub.HomePage
			if sub.ServerInterval > 0 {
				info = fmt.Sprintf("建议每 %d 小时更新  %s", sub.ServerInterval, info)
			}
			m.setPageStatus("profile-info", info)
		}
	}
	m.profileField("profile-yaml", text, "在这里粘贴 YAML")
	m.setPageStatus("profile-title", title)
	m.setPageStatus("profile-hint", hint)
	m.setPageStatus("profile-status", "")
	m.hideControl("profile-dialog", false)
}

const overrideExample = `dns:
  enable: true
  enhanced-mode: fake-ip
  nameserver: [223.5.5.5, 119.29.29.29]
  fake-ip-filter: ['+.lan']
  nameserver-policy:
    '+.example.org': 223.5.5.5
hosts:
  router.lan: 192.168.1.1
sniffer:
  enable: true
  sniff:
    HTTP: {ports: [80, 8080]}
    TLS: {ports: [443]}
`
const ruleExample = `rules:
  prepend:
    - DOMAIN,example.org,DIRECT
  append: []
  delete: []
`

func (m *Mod) closeProfile() {
	m.hideControl("profile-dialog", true)
	// Release large or sensitive input values when the dialog is closed.
	for _, id := range []string{"profile-url", "profile-ua", "profile-yaml"} {
		m.resetInput(id+"-slot", id, "")
	}
	m.profile = profileEditor{}
}

func (m *Mod) setProfileBusy(busy bool) {
	for id := range m.profile.fields {
		if field, ok := m.document.FindByID(id); ok {
			setDisabled(field, busy)
		}
	}
	for _, id := range []string{"profile-save", "profile-up", "profile-down", "profile-example", "profile-browse", "profile-clear"} {
		if btn, ok := m.document.FindByID(id); ok {
			setDisabled(btn, busy)
		}
	}
}

func (m *Mod) profileClick(action string) {
	p := &m.profile
	if p.result != nil {
		if action == "profile-close" || action == "profile-cancel" {
			p.cancel()
			m.setPageStatus("profile-status", "正在等待当前操作结束…")
		}
		return
	}
	f := p.fields
	switch action {
	case "profile-close", "profile-cancel":
		m.closeProfile()
		return
	case "profile-clear":
		m.profileField("profile-yaml", "", "在这里粘贴 YAML")
		return
	case "profile-example":
		if strings.TrimSpace(f["profile-yaml"]) != "" {
			m.setPageStatus("profile-status", "请先清空编辑区，再填入示例")
			return
		}
		text := overrideExample
		if p.id != "" {
			text += ruleExample
		}
		m.profileField("profile-yaml", text, "")
		return
	case "profile-browse":
		path, err := m.host.OpenFile(window.FileDialogOptions{Title: "选择本地订阅", Filters: []window.FileDialogFilter{{Name: "YAML", Extensions: []string{"yaml", "yml"}}}})
		if err != nil {
			m.setPageStatus("profile-status", "文件选择器不可用，可直接粘贴 YAML")
			return
		}
		if path == "" {
			return
		}
		text, err := core.ReadLocalYAML(path)
		if err != nil {
			m.setPageStatus("profile-status", err.Error())
			return
		}
		if f["profile-name"] == "" {
			m.profileField("profile-name", filepath.Base(path), "")
		}
		m.profileField("profile-yaml", text, "")
		return
	case "profile-save", "profile-up", "profile-down":
	default:
		return
	}
	id, mode, raw := p.id, p.mode, f["profile-yaml"]
	edit := core.Subscription{ID: id, Name: f["profile-name"], Description: f["profile-desc"]}
	if action == "profile-save" && mode == "remote" {
		interval, err := strconv.Atoi(strings.TrimSpace(f["profile-interval"]))
		timeout, err2 := strconv.Atoi(strings.TrimSpace(f["profile-timeout"]))
		if err != nil || interval < 0 || interval > 525600 || err2 != nil || timeout < 1 || timeout > 300 {
			m.setPageStatus("profile-status", "间隔需为 0–525600 分钟，超时需为 1–300 秒")
			return
		}
		edit.URL, edit.UserAgent = f["profile-url"], f["profile-ua"]
		edit.IntervalMinutes, edit.Timeout = interval, timeout
		edit.FollowInterval = f["profile-follow"] == "server"
		if f["profile-route"] != "auto" {
			edit.DownloadMode = f["profile-route"]
		}
	} else if action == "profile-save" && mode == "local" {
		if strings.TrimSpace(raw) == "" {
			m.setPageStatus("profile-status", "请选择文件或粘贴 YAML")
			return
		}
		edit.LocalYAML = raw
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	p.cancel, p.result = cancel, result
	p.moving = action != "profile-save"
	m.setProfileBusy(true)
	m.setPageStatus("profile-status", "正在校验并应用…")
	engine := m.engine
	go func() {
		defer cancel()
		var err error
		switch {
		case action == "profile-up":
			err = engine.MoveSubscription(id, -1)
		case action == "profile-down":
			err = engine.MoveSubscription(id, 1)
		case mode == "override":
			err = engine.SetOverrides(id, raw)
		default:
			_, err = engine.SaveSubscription(ctx, edit)
		}
		result <- err
	}()
}

func (m *Mod) finishProfileEdit() {
	select {
	case err := <-m.profile.result:
		m.profile.result = nil
		m.setProfileBusy(false)
		if err != nil {
			m.setPageStatus("profile-status", err.Error())
			return
		}
		if m.profile.moving {
			_, position, count := m.store.SubscriptionForEdit(m.profile.id)
			m.hideControl("profile-up", position <= 0)
			m.hideControl("profile-down", position < 0 || position >= count-1)
			m.setPageStatus("profile-status", "订阅顺序已调整，其他编辑请单独保存")
		} else {
			if m.profile.mode == "remote" && m.profile.id == "" {
				m.draftSubURL = ""
				m.resetInput("sub-url-slot", "sub-url", "订阅地址 https://example.com/sub")
			}
			m.closeProfile()
		}
		m.syncProfileRoot()
		if m.currentView == "rules" {
			m.renderRuleViews()
		}
		m.renderAll()
		m.setStatus("配置已保存并应用")
	default:
	}
}
