package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// followParent updates the first manual parent in profile order. The generated
// GCLASH selector is last. GLOBAL belongs exclusively to global mode.
func (e *Engine) followParent(ctx context.Context, client *Client, proxies map[string]CoreProxy, group string, profiles []string) string {
	state := e.store.NodeSnapshot()
	if !slices.Equal(profiles, state.ActiveProfiles()) {
		return ""
	}
	groups := state.ProxyGroups()
	parent := GroupName
	for _, candidate := range groups {
		if strings.EqualFold(candidate.Type, "select") && candidate.Name != GlobalModeGroup && slices.Contains(candidate.Proxies, group) {
			parent = candidate.Name
			break
		}
	}
	proxy := proxies[parent]
	if parent == group || !strings.EqualFold(proxy.Type, "Selector") || proxy.Now == group || !slices.Contains(proxy.All, group) {
		return ""
	}

	// Failure to inspect the optional parent must not prevent a manual pick.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rules, err := client.Rules(ctx)
	if err != nil {
		e.Log("warning", "无法读取分流规则，跳过自动切换父分组：%v", err)
		return ""
	}
	if rulesReach(proxies, rules, group) || !slices.Equal(profiles, e.store.ActiveProfiles()) {
		return ""
	}
	if err := client.Select(ctx, parent, group); err != nil {
		e.Log("warning", "未能切换父分组 %s：%v", ProxyLabel(parent), err)
		return ""
	}
	return parent
}

// Walk active chains only. A group used by even one specific rule is already
// useful on its own, so switching it must not redirect unrelated traffic.
func rulesReach(proxies map[string]CoreProxy, rules []CoreRule, group string) bool {
	seen := make(map[string]bool)
	for _, rule := range rules {
		for name := rule.Proxy; name != "" && !seen[name]; name = proxies[name].Now {
			if name == group {
				return true
			}
			seen[name] = true
		}
	}
	return false
}

// SelectGroup sets a preference (including from the tray). Reapplying a
// preference must never toggle it off.
func (e *Engine) SelectGroup(group, name string) error {
	_, err := e.selectGroup(selectionRequest{group: group, name: name})
	return err
}

// PickGroup handles a card click. Clicking the pinned member again clears the
// preference, even when the group is currently using another member.
func (e *Engine) PickGroup(group, name string) (CoreProxy, error) {
	return e.selectGroup(selectionRequest{group: group, name: name, toggle: true})
}

type selectionRequest struct {
	group, name string
	toggle      bool
	displayed   *CoreProxy
	revision    uint64
}

// PickDisplayed uses the pin shown on the clicked card. Two rapid clicks on
// an unpinned card should both select it, even if the first PUT has completed.
func (e *Engine) PickDisplayed(group CoreProxy, name string, revision uint64) (CoreProxy, error) {
	return e.selectGroup(selectionRequest{group: group.Name, name: name, toggle: true, displayed: &group, revision: revision})
}

// SelectDisplayed handles tray actions. Like a card, a menu item belongs to
// the configuration that produced it, but it always sets an absolute choice.
func (e *Engine) SelectDisplayed(group CoreProxy, name string, revision uint64) error {
	_, err := e.selectGroup(selectionRequest{group: group.Name, name: name, displayed: &group, revision: revision})
	return err
}

func (e *Engine) selectGroup(request selectionRequest) (CoreProxy, error) {
	group, name := request.group, request.name
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	defer e.routingRevision.Add(1)
	if group == "" {
		group = GroupName
	}
	if err := e.lifecycle.Err(); err != nil {
		return CoreProxy{}, err
	}
	settings, profiles := e.store.SelectionSnapshot()
	if request.displayed != nil && (request.revision != e.ConfigRevision() || e.appliedProfiles != nil && !slices.Equal(profiles, e.appliedProfiles)) {
		return CoreProxy{}, fmt.Errorf("配置已更新，请重新选择节点")
	}
	client := e.Client()
	live := e.Enabled && client != nil && e.ProcessAlive()
	ctx, cancel := context.WithTimeout(e.lifecycle, 10*time.Second)
	defer cancel()
	var proxy CoreProxy
	if request.displayed != nil {
		proxy = *request.displayed
		if live && !settings.DisableAutoClose {
			readCtx, stop := context.WithTimeout(ctx, 2*time.Second)
			previous, err := client.Proxy(readCtx, group)
			stop()
			if err != nil {
				e.Log("warning", "无法读取分组 %s 的原出口：%v", ProxyLabel(group), err)
			}
			proxy.Now = previous.Now
		}
	} else if live {
		// A failed read of the old route must not prevent a selection. The
		// controller will validate the group and member on the write.
		readCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		proxies, err := client.Proxies(readCtx)
		stop()
		if err != nil {
			e.Log("warning", "无法读取分组 %s 的原出口：%v", ProxyLabel(group), err)
		}
		proxy = proxies[group]
	}
	if proxy.Name == "" && len(proxy.All) == 0 {
		proxy = e.store.NodeSnapshot().ProxyView(nil).ByName[group]
		if live {
			proxy.Now = ""
		}
	}
	if !proxy.Selectable() {
		return CoreProxy{}, fmt.Errorf("分组 %s 不支持手动选择", ProxyLabel(group))
	}
	if name == "" || (!live && len(proxy.All) > 0 && !slices.Contains(proxy.All, name)) {
		return CoreProxy{}, fmt.Errorf("分组 %s 中没有 %s", ProxyLabel(group), ProxyLabel(name))
	}
	if request.toggle && proxy.Automatic() && proxy.Fixed == name {
		name = ""
	}
	previous := proxy.Now
	parent := ""
	if live {
		// PUT and DELETE are authoritative. A group's next reported Now can
		// lag behind a successful write, or reflect a health-check fallback.
		var err error
		if name == "" {
			err = client.Unfix(ctx, group)
		} else {
			err = client.Select(ctx, group, name)
		}
		if err != nil {
			return CoreProxy{}, err
		}
	}
	e.stopRestoring()
	if proxy.Automatic() {
		proxy.Fixed, proxy.Now = name, ""
	} else {
		proxy.Now = name
	}
	if live {
		follow := name != "" && settings.Mode == ModeRule && !settings.DisableAutoFollow && group != GroupName && group != GlobalModeGroup
		if follow || proxy.Automatic() {
			proxies, err := client.Proxies(ctx)
			if err != nil {
				e.Log("warning", "已提交分组 %s 的选择，刷新出口失败：%v", ProxyLabel(group), err)
			} else {
				if current, ok := proxies[group]; ok {
					proxy = current
				}
				if follow {
					parent = e.followParent(ctx, client, proxies, group, profiles)
				}
			}
		}
	}
	// Only touch the groups involved in this click. A concurrent profile
	// update may already have repaired a different group's selection.
	err := e.store.Update(func(state *State) error {
		// A subscription can be changed in the store while the controller
		// operation is in flight. Never write into the new profile.
		if !slices.Equal(profiles, state.ActiveProfiles()) {
			return fmt.Errorf("订阅已经切换")
		}
		state.Settings.rememberChoice(group, name)
		if parent != "" {
			state.Settings.rememberChoice(parent, group)
		}
		return nil
	})
	if err != nil {
		if !live {
			return CoreProxy{}, err
		}
		e.Log("warning", "已更新分组 %s，保存选择失败：%v", ProxyLabel(group), err)
	}
	if live && !settings.DisableAutoClose && (previous != "" || parent != "") {
		e.background.Go(func() { e.closePreviousConnections(client, previous, parent) })
	}
	return proxy, nil
}

// The previous member and a newly redirected parent can occur anywhere in a
// connection's chain, including connections made through a manual mixed port.
func (e *Engine) closePreviousConnections(client *Client, previous, parent string) {
	ctx, cancel := context.WithTimeout(e.lifecycle, 5*time.Second)
	defer cancel()
	stats, err := client.Stats(ctx)
	if err != nil {
		e.Log("warning", "节点已切换，读取旧连接失败：%v", err)
		return
	}
	var workers sync.WaitGroup
	slots := make(chan struct{}, 16)
	for _, conn := range stats.Connections {
		if conn.ID == "" || !(previous != "" && slices.Contains(conn.Chains, previous) ||
			parent != "" && slices.Contains(conn.Chains, parent)) {
			continue
		}
		select {
		case slots <- struct{}{}:
			workers.Go(func() {
				defer func() { <-slots }()
				if err := client.CloseConnection(ctx, conn.ID); err != nil && ctx.Err() == nil {
					e.Log("warning", "节点已切换，关闭旧连接失败：%v", err)
				}
			})
		case <-ctx.Done():
			workers.Wait()
			return
		}
	}
	workers.Wait()
}

// globalExitTarget follows GLOBAL's member order, preferring a visible group
// over a bare node. A running non-default route is already a usable choice.
func globalExitTarget(proxies map[string]CoreProxy) string {
	global := proxies[GlobalModeGroup]
	if global.Now != "DIRECT" && global.Now != "REJECT" {
		return ""
	}
	first := ""
	for _, name := range global.All {
		if name == "DIRECT" || name == "REJECT" {
			continue
		}
		if first == "" {
			first = name
		}
		if p, ok := proxies[name]; ok && !p.Hidden && p.IsGroup() {
			return name
		}
	}
	return first
}

func leaveDefaultGlobalExit(ctx context.Context, client *Client, proxies map[string]CoreProxy) error {
	if name := globalExitTarget(proxies); name != "" {
		return client.Select(ctx, GlobalModeGroup, name)
	}
	return nil
}

func (e *Engine) closeAllAfterSwitch(client *Client) {
	if client == nil {
		return
	}
	e.background.Go(func() {
		ctx, cancel := context.WithTimeout(e.lifecycle, 5*time.Second)
		defer cancel()
		if err := client.CloseAllConnections(ctx); err != nil && ctx.Err() == nil {
			e.Log("warning", "关闭原有连接失败：%v", err)
		}
	})
}
