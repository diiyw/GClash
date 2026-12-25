package app

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"gclash/core"

	"github.com/onix-engine/onix/module"
)

type updatePhase int

const (
	updateIdle updatePhase = iota
	updateChecking
	updateAvailable
	updateDownloading
	updateReady
	updateInstalling
)

type updateEvent struct {
	release  *core.AppRelease
	path     string
	percent  int
	progress bool
	err      error
}

type appUpdate struct {
	ctx       context.Context
	cancel    context.CancelFunc
	events    chan updateEvent
	wake      func()
	quit      func()
	phase     updatePhase
	release   *core.AppRelease
	path      string
	percent   int
	message   string
	dismissed bool
	nextCheck time.Time
}

func (m *Mod) initAppUpdate(c *module.Context) {
	u := &m.appUpdate
	u.ctx, u.cancel = context.WithCancel(context.Background())
	u.events = make(chan updateEvent, 4)
	if host := c.Host(); host != nil {
		u.wake = host.RequestRender
		u.quit = m.session.Quit
		if u.quit == nil {
			u.quit = host.RequestClose
		}
		m.checkAppUpdate()
	}
	if node, ok := m.document.FindByID("app-version"); ok {
		node.SetText("当前版本 " + core.AppVersion())
	}
	m.renderAppUpdate()
}

func (u *appUpdate) send(event updateEvent) {
	select {
	case u.events <- event:
		if u.wake != nil {
			u.wake()
		}
	case <-u.ctx.Done():
	}
}

func (m *Mod) checkAppUpdate() {
	u := &m.appUpdate
	if u.phase != updateIdle && u.phase != updateAvailable {
		return
	}
	u.phase = updateChecking
	u.nextCheck = time.Now().Add(6 * time.Hour)
	u.message = "正在检查更新…"
	go func() {
		release, err := m.engine.CheckAppUpdate(u.ctx)
		u.send(updateEvent{release: release, err: err})
	}()
	m.renderAppUpdate()
}

func (m *Mod) pollAppUpdate() {
	u := &m.appUpdate
	if (u.phase == updateIdle || u.phase == updateAvailable) && !u.nextCheck.IsZero() && time.Now().After(u.nextCheck) {
		m.checkAppUpdate()
	}
	changed := false
	for len(u.events) > 0 {
		e := <-u.events
		changed = true
		switch {
		case e.progress:
			u.percent = e.percent
		case u.phase == updateChecking:
			u.phase = updateIdle
			switch {
			case e.err != nil:
				u.message = "检查失败：" + e.err.Error()
				if u.release != nil {
					u.phase = updateAvailable
					u.message += "。仍可下载 " + u.release.Version
				}
			case e.release == nil:
				u.release = nil
				u.message = "已是最新版本"
			default:
				if u.release == nil || u.release.Version != e.release.Version {
					u.dismissed = false
				}
				u.release = e.release
				u.phase = updateAvailable
				u.message = "可更新至 GClash " + u.release.Version
				if core.AppVersion() == "dev" {
					u.message = "可安装 GClash 正式版 " + u.release.Version
				}
			}
		case u.phase == updateDownloading:
			if e.err != nil {
				u.phase = updateAvailable
				u.message = "下载失败：" + e.err.Error()
			} else {
				u.path = e.path
				u.phase = updateReady
				u.message = "GClash " + u.release.Version + " 已下载并校验"
			}
		case u.phase == updateInstalling:
			if e.err != nil {
				u.phase = updateAvailable
				u.path = ""
				u.message = "请重新下载更新：" + e.err.Error()
			} else if err := core.OpenAppInstaller(u.path); err != nil {
				u.phase = updateReady
				u.message = "无法打开安装包：" + err.Error()
			} else {
				u.quit()
			}
		}
	}
	if changed {
		m.renderAppUpdate()
	}
}

func (m *Mod) appUpdateAction(id string) {
	u := &m.appUpdate
	switch id {
	case "app-update-later":
		u.dismissed = true
	case "app-update-check":
		u.dismissed = false
		if u.phase == updateIdle || u.phase == updateAvailable {
			// Only background checks may fall back to a previous release on failure.
			u.release = nil
			m.checkAppUpdate()
			return
		}
	case "app-update-action":
		switch u.phase {
		case updateAvailable:
			u.phase = updateDownloading
			u.percent = 0
			dir := filepath.Join(m.store.Dir(), "updates")
			go func(release *core.AppRelease) {
				path, err := m.engine.DownloadAppUpdate(u.ctx, release, dir, func(p int) {
					u.send(updateEvent{progress: true, percent: p})
				})
				u.send(updateEvent{path: path, err: err})
			}(u.release)
		case updateReady:
			if u.quit == nil {
				return
			}
			u.phase = updateInstalling
			u.message = "正在打开安装包…"
			go func(release *core.AppRelease, path string) {
				u.send(updateEvent{err: release.Verify(path)})
			}(u.release, u.path)
		}
	}
	m.renderAppUpdate()
}

func (m *Mod) renderAppUpdate() {
	u := &m.appUpdate
	banner, _ := m.document.FindByID("app-update-banner")
	banner.SetHidden(u.dismissed || u.phase < updateAvailable)
	msg := u.message
	if u.phase == updateDownloading {
		msg = fmt.Sprintf("正在下载 GClash %s · %d%%", u.release.Version, u.percent)
	}
	for _, id := range []string{"app-update-message", "app-update-status"} {
		node, _ := m.document.FindByID(id)
		node.SetText(msg)
	}
	check, _ := m.document.FindByID("app-update-check")
	check.SetHidden(u.phase == updateChecking)
	if u.phase <= updateAvailable {
		check.SetText("检查更新")
	} else {
		check.SetText("查看更新")
	}
	progress, _ := m.document.FindByID("app-update-progress")
	progress.SetHidden(u.phase != updateDownloading)
	if u.phase == updateDownloading {
		bar, _ := m.document.FindByID("app-update-bar")
		bar.SetAttribute("style", fmt.Sprintf("width:%d%%", u.percent))
		progress.SetAttribute("aria-valuenow", fmt.Sprint(u.percent))
	}
	action, _ := m.document.FindByID("app-update-action")
	action.SetHidden(u.phase != updateAvailable && u.phase != updateReady)
	if u.phase == updateReady {
		action.SetText("立即安装")
	} else {
		action.SetText("下载更新")
	}
}
