package core

import (
	"context"
	"slices"
	"time"
)

// Restoration runs under lifecycleMu. A new config, process or user selection
// supersedes the old work, including while its providers are still loading.
func (e *Engine) stopRestoring() {
	if e.cancelRestore != nil {
		e.cancelRestore()
		e.cancelRestore = nil
	}
}

// A zero-length GLOBAL choice means "leave the built-in default" and never
// becomes a saved user preference.
func selectionRequests(s Settings) map[string]string {
	pending := make(map[string]string, len(s.GroupSelections)+1)
	for group, name := range s.GroupSelections {
		if group != "" && name != "" {
			pending[group] = name
		}
	}
	if s.Selected != "" && s.Selected != GroupName {
		pending[GroupName] = s.Selected
	}
	if s.Mode == ModeGlobal && pending[GlobalModeGroup] == "" {
		pending[GlobalModeGroup] = ""
	}
	return pending
}

// The controller can answer /version before publishing the complete proxy
// table. Selection failures must not turn a successful reload into a restart.
func (e *Engine) restoreSelections(parent context.Context, client *Client, settings Settings) {
	e.stopRestoring()
	profiles := e.store.ActiveProfiles()
	switched := e.appliedProfiles != nil && !slices.Equal(e.appliedProfiles, profiles)
	e.appliedProfiles = profiles
	if switched {
		// Changing the active profiles invalidates even unrelated routes.
		defer e.closeAllAfterSwitch(client)
	}
	pending := selectionRequests(settings)
	if len(pending) == 0 {
		return
	}
	warned := make(map[string]bool)
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	first, err := client.Proxies(ctx)
	if err == nil {
		e.restorePass(ctx, client, pending, warned, first, nil)
	}
	if len(pending) == 0 {
		return
	}
	select {
	case <-time.After(time.Second):
		if second, err := client.Proxies(ctx); err == nil {
			if !switched {
				first = nil // Preserve temporarily absent records on startup.
			}
			e.restorePass(ctx, client, pending, warned, second, first)
		}
	case <-ctx.Done():
	}
	if switched || len(pending) == 0 || parent.Err() != nil {
		return
	}
	retry, stop := context.WithTimeout(e.lifecycle, 30*time.Second)
	e.cancelRestore = stop
	e.background.Go(func() {
		defer stop()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for len(pending) > 0 {
			select {
			case <-retry.Done():
				if retry.Err() == context.DeadlineExceeded {
					e.Log("warning", "仍有 %d 个分组未能恢复选择，保留已保存的偏好", len(pending))
				}
				return
			case <-ticker.C:
			}
			// Do not wait for the lifecycle lock during shutdown. Fetching a
			// slow provider snapshot also must not block a new user action.
			proxies, err := client.Proxies(retry)
			if err != nil || !e.lifecycleMu.TryLock() {
				continue
			}
			if retry.Err() == nil && e.Client() == client && e.ProcessAlive() {
				before := len(pending)
				ctx, cancel := context.WithTimeout(retry, 3*time.Second)
				e.restorePass(ctx, client, pending, warned, proxies, nil)
				cancel()
				if len(pending) != before {
					e.routingRevision.Add(1)
				}
			}
			e.lifecycleMu.Unlock()
		}
	})
}

// previous is supplied only on a profile switch. Two complete snapshots must
// agree that a saved member disappeared before we repair its record.
func (e *Engine) restorePass(ctx context.Context, client *Client, pending map[string]string, warned map[string]bool, proxies, previous map[string]CoreProxy) {
	repairs := make(map[string]string)
	for group, name := range pending {
		if ctx.Err() != nil {
			break
		}
		proxy, ok := proxies[group]
		if !ok || len(proxy.All) == 0 {
			if _, existed := previous[group]; !ok && !existed && name != "" && len(previous) > 0 && len(proxies) > 0 {
				repairs[group] = ""
			}
			continue
		}
		if !proxy.Selectable() {
			delete(pending, group)
			continue
		}
		if name == "" {
			if err := leaveDefaultGlobalExit(ctx, client, proxies); err != nil {
				e.Log("warning", "选择全局默认出口失败：%v", err)
			}
			delete(pending, group)
			continue
		}
		if !slices.Contains(proxy.All, name) {
			if old := previous[group]; len(old.All) > 0 && !slices.Contains(old.All, name) {
				repairs[group] = ""
				if slices.Contains(proxy.All, proxy.Now) {
					repairs[group] = proxy.Now
				}
			}
			continue
		}
		current := proxy.Now
		if proxy.Automatic() {
			current = proxy.Fixed
		}
		if current != name {
			if err := client.Select(ctx, group, name); err != nil {
				if !warned[group] && ctx.Err() == nil {
					e.Log("warning", "分组 %s 未能恢复 %s：%v", ProxyLabel(group), ProxyLabel(name), err)
					warned[group] = true
				}
				continue
			}
		}
		delete(pending, group)
	}
	if len(repairs) > 0 {
		err := e.store.Update(func(state *State) error {
			if e.appliedProfiles != nil && !slices.Equal(e.appliedProfiles, state.ActiveProfiles()) {
				return nil
			}
			active := selectionRequests(state.Settings)
			for group, replacement := range repairs {
				if active[group] == pending[group] {
					state.Settings.rememberChoice(group, replacement)
				}
			}
			return nil
		})
		if err != nil {
			e.Log("warning", "保存已修复的分组选择失败：%v", err)
		}
	}
}
