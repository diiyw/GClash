package app

import (
	"context"
	"slices"
	"time"

	"gclash/core"
)

// Automatic detection is opt-in and scoped to the overview. It always probes
// the active leaf, even when the user is browsing a parent group's members.
type autoDelayCheck struct {
	key    delayKey
	name   string
	next   time.Time
	cancel context.CancelFunc
	result <-chan int
}

func (c *autoDelayCheck) stop() {
	if c.cancel != nil {
		c.cancel()
	}
	*c = autoDelayCheck{}
}

func (m *Mod) scheduleAutoDelay(nodes map[string]*core.Node) {
	c := &m.autoDelay
	if !m.settings.AutoDelay || m.settings.Mode == core.ModeDirect || !m.engine.Enabled || len(m.overviewPath) == 0 {
		c.stop()
		return
	}
	leaf := m.overviewPath[len(m.overviewPath)-1]
	if !slices.Contains(leaf.All, leaf.Now) || leaf.Now == "" {
		c.stop()
		return
	}
	target := displayMember(leaf.Now, leaf, 0, m.proxyView, nodes)
	if unresolvedNode(target) {
		c.stop()
		return
	}
	key := delayKey{leaf.Name, target.ID}
	if key != c.key || c.name != target.Name {
		c.stop()
		c.key, c.name, c.next = key, target.Name, time.Now().Add(100*time.Millisecond)
	}
}

func (m *Mod) pollAutoDelay() {
	c := &m.autoDelay
	if c.name == "" {
		return
	}
	if m.currentView != "overview" || !m.engine.ProcessAlive() {
		c.stop()
		return
	}
	if c.result != nil {
		select {
		case delay := <-c.result:
			c.cancel()
			c.cancel, c.result = nil, nil
			now := time.Now()
			c.next = now.Add(time.Duration(max(1, m.settings.AutoDelayMinutes)) * time.Minute)
			if delay != 0 && !m.testing {
				if m.delays == nil {
					m.delays = make(map[delayKey]delayEntry)
				}
				m.delays[c.key] = delayEntry{delay, now}
				m.liveProxies = nil
				m.engine.NotifyProxyChange()
				m.renderOverviewProxy()
			}
		default:
		}
		return
	}
	if time.Now().Before(c.next) || m.testing {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan int, 1)
	c.cancel, c.result = cancel, result
	engine, group, name := m.engine, c.key.group, c.name
	go func() {
		defer cancel()
		result <- engine.MeasureDelays(ctx, group, []string{name})[name]
	}()
}
