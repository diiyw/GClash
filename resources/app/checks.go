package app

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"gclash/core"

	"github.com/onix-engine/onix/module"
)

func connectionEnded(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func checkFailure(err error) string {
	var netErr net.Error
	switch {
	case connectionEnded(err):
		return "连接中断"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "请求超时"
	default:
		return "请求失败"
	}
}

func (m *Mod) renderChecks(results []core.ExitCheck, busy bool, failure error) {
	m.tools.expanded = ""
	start, _ := m.document.FindByID("check-start")
	setDisabled(start, busy)
	start.SetAttribute("aria-busy", strconv.FormatBool(busy))
	spin, _ := start.FindByID("check-run-icon")
	spin.SetAttribute("class", "")
	title, summary := "开始检测", "等待检测"
	switch {
	case busy:
		title, summary = "检测中…", "正在检测出口和服务…"
		spin.SetAttribute("class", "sub-refreshing")
	case failure != nil:
		title, summary = "重新检测", m.tr(failure.Error())
	case len(results) > 0:
		title = "重新检测"
		available, ended := 0, 0
		for _, r := range results {
			if r.Service != "IP" && r.Accessible {
				available++
			}
			if connectionEnded(r.Err) {
				ended++
			}
		}
		summary = fmt.Sprintf(m.tr("%d 项服务 · %d 项可访问"), len(results)-1, available)
		if ended == len(results) {
			summary = fmt.Sprintf(m.tr("%d 项连接中断 · EOF"), ended)
		}
	}
	m.setPageStatus("check-start-label", title)
	m.setPageStatus("check-summary", summary)
	list, _ := m.document.FindByID("check-list")
	list.Clear()
	if len(results) == 0 {
		results = core.PendingExitChecks()
	}
	for i, result := range results {
		if result.Service == "IP" {
			m.renderExitIP(result, busy)
		} else {
			m.appendCheck(list, result, strconv.Itoa(i), busy)
		}
	}
}

func (m *Mod) renderExitIP(r core.ExitCheck, busy bool) {
	value, reason, detail := r.IP, "", ""
	switch {
	case busy:
		value = m.tr("检测中…")
	case r.Err != nil:
		reason, detail = checkFailure(r.Err), r.Err.Error()
	case r.StatusCode != 0 && !r.Accessible:
		reason, detail = r.Summary, fmt.Sprintf("HTTP %d · %s", r.StatusCode, m.tr(r.Summary))
	case r.IP == "":
		value = "—"
	}
	m.setPageStatus("check-ip-value", value)
	m.setPageStatus("check-ip-location", r.Location)
	m.setPageStatus("check-ip-org", r.Org)
	m.hideControl("check-ip-meta", r.Location == "" && r.Org == "")
	m.setPageStatus("check-ip-reason", reason)
	m.setPageStatus("check-ip-detail", detail)
	m.hideControl("check-ip-detail", true)
	btn, _ := m.document.FindByID("check-ip-error")
	btn.SetHidden(detail == "")
	btn.SetAttribute("aria-expanded", "false")
}

func (m *Mod) appendCheck(list module.HTMLNode, r core.ExitCheck, key string, busy bool) {
	template, _ := m.document.FindByID("check-template")
	row := template.Clone()
	row.RemoveAttribute("id")
	part := func(id string) module.HTMLNode {
		n, _ := row.FindByID("check-" + id)
		n.RemoveAttribute("id")
		return n
	}
	brand, _, _ := strings.Cut(r.Service, " ")
	part("logo").SetAttribute("src", "icons/service-"+strings.ToLower(brand)+".svg")
	part("name").SetText(r.Service)
	text, kind, detail, elapsed := "待检测", "", "", ""
	switch {
	case busy:
		text = "检测中…"
	case r.Err != nil:
		text, kind, detail = checkFailure(r.Err), "error", r.Err.Error()
	case r.StatusCode != 0:
		elapsed = fmt.Sprintf("%d ms", r.Latency.Milliseconds())
		text, kind = r.Summary, "ok"
		if !r.Accessible {
			kind = "warn"
			detail = fmt.Sprintf("HTTP %d · %s", r.StatusCode, m.tr(text))
		}
	}
	part("time").SetText(elapsed)
	part("text").SetText(m.tr(text))
	status, icon := part("status"), part("icon")
	if kind == "" {
		status.SetAttribute("class", "check-status status-line")
		icon.SetHidden(true)
	} else {
		status.SetAttribute("class", "check-status check-"+kind)
		icon.SetAttribute("src", "icons/result-"+kind+".svg")
	}
	part("arrow").SetHidden(detail == "")
	btn, desc := part("toggle"), part("detail")
	btn.SetAttribute("id", "check-toggle-"+key)
	desc.SetAttribute("id", "check-detail-"+key)
	setDisabled(btn, detail == "")
	if detail != "" {
		btn.SetAttribute("aria-expanded", "false")
		btn.SetAttribute("aria-controls", "check-detail-"+key)
		desc.SetText(detail)
	}
	list.Append(row)
}

func (m *Mod) toggleCheck(id string) {
	set := func(id string, open bool) {
		detail := strings.Replace(id, "check-toggle-", "check-detail-", 1)
		if id == "check-ip-error" {
			detail = "check-ip-detail"
		}
		if button, ok := m.document.FindByID(id); ok {
			button.SetAttribute("aria-expanded", strconv.FormatBool(open))
			m.hideControl(detail, !open)
		}
	}
	old := m.tools.expanded
	if old != "" {
		set(old, false)
	}
	m.tools.expanded = ""
	if old != id {
		set(id, true)
		m.tools.expanded = id
	}
}
