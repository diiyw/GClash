package core

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Keep zero as "never tested" and -1 as timeout in existing node records.
const (
	DelayTimeout = -1
	DelayError   = -2
	DelayTTL     = 30 * time.Minute
)

func ValidTestURL(value string) bool {
	u, err := url.Parse(strings.TrimSpace(value))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

// The per-group override is for manual tests only. It never edits a
// subscription's health check, which could affect the group's current exit.
func (s Settings) DelayURL(group CoreProxy) string {
	for _, candidate := range []string{s.GroupTestURLs[group.Name], group.TestURL, s.TestURL} {
		if ValidTestURL(candidate) {
			return strings.TrimSpace(candidate)
		}
	}
	return DefaultSettings().TestURL
}

func (e *Engine) TestProxy(name string) map[string]int {
	return e.TestNodeDelays([]string{name})
}

func (e *Engine) TestGroup(group string) map[string]int {
	return e.MeasureDelays(e.lifecycle, group, nil)
}

func (e *Engine) TestAll() map[string]int {
	return e.TestNodeDelays(nil)
}

func (e *Engine) TestNodeDelays(names []string) map[string]int {
	return e.MeasureDelays(e.lifecycle, "", names)
}

// MeasureDelays probes individual members, including nested groups. Calling
// /group/{name}/delay instead would clear the group's fixed preference.
func (e *Engine) MeasureDelays(parent context.Context, group string, names []string) map[string]int {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(e.lifecycle, cancel)
	defer stop()
	readCtx, done := context.WithTimeout(ctx, 4*time.Second)
	proxies, err := e.pickerProxies(readCtx, client)
	done()
	if err != nil {
		return nil
	}
	config := proxies[group]
	config.Name = group
	if names == nil {
		if group != "" {
			names = config.All
		} else {
			for name, p := range proxies {
				if testableType(p.Type) {
					names = append(names, name)
				}
			}
		}
	}
	targets := make([]DelayTarget, 0, len(names))
	for _, name := range names {
		if _, ok := proxies[name]; ok {
			targets = append(targets, DelayTarget{Name: name, Key: name})
		} else if node, ok := config.ProviderMember(name, 0); ok {
			targets = append(targets, DelayTarget{Name: name, Key: name, Provider: node.Provider})
		}
	}
	return e.ProbeMembers(ctx, config, targets)
}

type DelayTarget struct {
	Key, Name, Provider string
}

// ProbeMembers uses the same occurrence and provider as the displayed card.
func (e *Engine) ProbeMembers(parent context.Context, config CoreProxy, targets []DelayTarget) map[string]int {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(e.lifecycle, cancel)
	defer stop()
	settings := e.store.SettingsSnapshot()
	keys := make([]string, 0, len(targets))
	lookup := make(map[string]DelayTarget, len(targets))
	for _, target := range targets {
		if _, ok := lookup[target.Key]; ok || target.Name == "" {
			continue
		}
		keys = append(keys, target.Key)
		lookup[target.Key] = target
	}
	timeout := time.Duration(min(settings.TestTimeout, 32767)) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(DefaultSettings().TestTimeout) * time.Millisecond
	}
	testURL := settings.DelayURL(config)
	return measureBatch(ctx, keys, func(key string) int {
		return measureOnce(ctx, client, lookup[key], testURL, timeout)
	})
}

func measureOnce(ctx context.Context, client *Client, target DelayTarget, testURL string, timeout time.Duration) int {
	attempt, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ms, err := client.memberDelay(attempt, target.Provider, target.Name, testURL, timeout)
	if err != nil {
		var api *APIError
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &api) && api.Status == http.StatusGatewayTimeout {
			return DelayTimeout
		}
		return DelayError
	}
	if ms > 100000 {
		return DelayError
	}
	if ms <= 0 || ms >= int(timeout.Milliseconds()) {
		return DelayTimeout
	}
	return ms
}

// A timed-out request gets one retry. Keep at most ten first attempts and
// ten detached retries active, so an unresponsive node does not stall a batch.
func measureBatch(ctx context.Context, names []string, probe func(string) int) map[string]int {
	results := make(map[string]int, len(names))
	var mu sync.Mutex
	var workers sync.WaitGroup
	limit := min(10, len(names))
	slots, retries := make(chan struct{}, limit), make(chan struct{}, limit)
	wait := func(delay time.Duration) bool {
		if delay <= 0 {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
			return true
		}
	}
	for i, name := range names {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			workers.Wait()
			return results
		}
		workers.Go(func() {
			slot := slots
			defer func() { <-slot }()
			if i > 0 && !wait(rand.N(200*time.Millisecond)) {
				return
			}
			if ctx.Err() != nil {
				return
			}
			start := time.Now()
			delay := probe(name)
			if delay == DelayTimeout && ctx.Err() == nil {
				select {
				case retries <- struct{}{}:
					<-slots
					slot = retries
				default:
				}
				delay = probe(name)
			}
			if !wait(500*time.Millisecond - time.Since(start)) {
				return
			}
			mu.Lock()
			results[name] = delay
			mu.Unlock()
		})
	}
	workers.Wait()
	return results
}
