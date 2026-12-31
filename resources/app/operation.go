package app

import (
	"time"

	"gclash/internal/desktop"
)

// Keep all document changes on the UI thread. The session retains a pending
// operation if the user closes and reopens the main window from the tray.
type operationDialog struct {
	task                 *desktop.SettingsTask
	showUntil, dismissAt time.Time
}

func (m *Mod) startOperation(kind desktop.Operation, run func() error) {
	m.session.StartSettingsTask(desktop.SettingsTask{Kind: kind, Run: run}, m.wakeTun)
	m.pollOperation()
}

func (m *Mod) showOperation(icon, title, detail string) {
	img, _ := m.document.FindByID("operation-icon")
	img.SetAttribute("src", "icons/"+icon+".svg")
	if icon == "progress" {
		img.SetAttribute("class", "sub-refreshing")
	} else {
		img.RemoveAttribute("class")
	}
	m.setPageStatus("operation-title", title)
	m.setPageStatus("operation-info", detail)
	m.hideControl("operation-actions", icon != "result-error")
	m.hideControl("operation-dialog", false)
}

func (m *Mod) dismissOperation() {
	m.operation = operationDialog{}
	m.hideControl("operation-dialog", true)
}

func (m *Mod) operationClick(id string) {
	if m.session.SettingsTask != nil {
		return
	}
	task := m.operation.task
	if !m.operation.dismissAt.IsZero() || id == "operation-close" {
		m.dismissOperation()
	} else if id == "operation-retry" {
		m.dismissOperation()
		m.session.StartSettingsTask(*task, m.wakeTun)
		m.pollOperation()
	}
}

func (m *Mod) disableOperations(disabled bool) {
	for _, id := range []string{"set-save", "core-restart"} {
		button, _ := m.document.FindByID(id)
		setDisabled(button, disabled)
	}
}

func (m *Mod) pollOperation() {
	task := m.session.SettingsTask
	if task == nil {
		if !m.operation.dismissAt.IsZero() && time.Now().After(m.operation.dismissAt) {
			m.dismissOperation()
		}
		return
	}
	if m.operation.task != task {
		m.operation = operationDialog{task: task, showUntil: time.Now().Add(300 * time.Millisecond)}
		m.disableOperations(true)
		m.setPageStatus("set-status", "")
		if task.Kind == desktop.SaveSettings {
			m.showOperation("progress", "正在保存设置…", "正在应用配置")
		} else {
			m.showOperation("progress", "正在重启内核…", "等待 mihomo 启动")
		}
		return
	}
	// Avoid flashing two different icons in consecutive frames on fast saves.
	if time.Now().Before(m.operation.showUntil) {
		return
	}
	select {
	case err := <-task.Done:
		m.session.SettingsTask = nil
		m.disableOperations(false)
		if task.OnFinish != nil {
			task.OnFinish(err)
		}
		if err != nil {
			title := "重启内核失败"
			if task.Kind == desktop.SaveSettings {
				title = "设置未保存"
			}
			m.showOperation("result-error", title, m.tr(err.Error()))
			m.setPageStatus("set-status", m.tr(title)+" · "+m.tr(err.Error()))
			m.refreshStatus()
			return
		}
		title, detail := "内核已重启", "mihomo 已启动"
		if task.Kind == desktop.SaveSettings {
			m.settings = m.store.SettingsSnapshot()
			m.applySettingsDraft(m.settings)
			m.renderSettingsForm()
			title, detail = "设置已保存并应用", "配置已生效"
		}
		m.renderAll()
		m.refreshStatus()
		m.setPageStatus("set-status", title)
		m.showOperation("result-ok", title, detail)
		m.operation.dismissAt = time.Now().Add(time.Second)
	default:
	}
}
