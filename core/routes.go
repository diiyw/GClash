package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ProviderStatus joins core telemetry to profile ownership. Compatible
// providers are synthetic group adapters and have no remote document.
type ProviderStatus struct {
	ID, Name, Profile, Vehicle string
	Nodes, Alive, Checked      int
	Updated                    time.Time
	Quota                      SubscriptionUserInfo
	Members                    []string
}

func (e *Engine) ProxyProviders(ctx context.Context) ([]ProviderStatus, error) {
	c := e.Client()
	if c == nil || !e.Enabled || !e.ProcessAlive() {
		return nil, errors.New("内核未运行")
	}
	var data struct {
		Providers map[string]providerInfo `json:"providers"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/providers/proxies", nil, &data); err != nil {
		return nil, err
	}
	owners := map[string]ProviderStatus{}
	for _, sub := range e.store.NodeSnapshot().Subscriptions {
		if !sub.Enabled {
			continue
		}
		for name := range sub.ProxyProviders {
			id := subscriptionRuleProviderName(sub, name)
			owners[id] = ProviderStatus{ID: id, Name: name, Profile: SubscriptionLabel(sub)}
		}
	}
	var result []ProviderStatus
	for _, id := range slices.Sorted(maps.Keys(data.Providers)) {
		v := data.Providers[id]
		if strings.EqualFold(v.Vehicle, "Compatible") {
			continue
		}
		row, ok := owners[id]
		if !ok {
			row.ID, row.Name = id, id
		}
		row.Nodes, row.Vehicle, row.Updated, row.Quota = len(v.Proxies), v.Vehicle, v.Updated, v.Quota
		for _, p := range v.Proxies {
			row.Members = append(row.Members, p.Name)
			if p.Alive != nil {
				row.Checked++
				if *p.Alive {
					row.Alive++
				}
			}
		}
		result = append(result, row)
	}
	return result, nil
}

func (e *Engine) UpdateProxyProviders(ctx context.Context, id string) error {
	rows, err := e.ProxyProviders(ctx)
	if err != nil {
		return err
	}
	c := e.Client()
	if c == nil {
		return errors.New("内核未运行")
	}
	var failed error
	count := 0
	for _, p := range rows {
		if id != "" && p.ID != id || !strings.EqualFold(p.Vehicle, "http") {
			continue
		}
		count++
		if _, err := c.do(ctx, http.MethodPut, "/providers/proxies/"+url.PathEscape(p.ID), nil, nil); err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", p.Name, err))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if count == 0 {
		return errors.New("没有可更新的 HTTP 提供者")
	}
	e.NotifyProxyChange()
	return failed
}

// Runtime names can change when subscriptions are refreshed or reordered.
type ChainHop struct {
	Subscription string `json:"subscription,omitempty"`
	Key          string `json:"key"`
}

func (n Node) ChainHop() ChainHop {
	if n.SubID != "" {
		return ChainHop{n.SubID, providerName(n)}
	}
	return ChainHop{Key: n.ID}
}

type ProxyChain struct {
	Enabled bool       `json:"enabled"`
	Hops    []ChainHop `json:"hops,omitempty"`
}

// Patch only the render copy. Disabling the chain restores any original
// dialers. Refuse to silently route an active chain through a different exit.
func (chain ProxyChain) apply(nodes []Node) error {
	if !chain.Enabled {
		return nil
	}
	if len(chain.Hops) < 2 {
		return errors.New("链式代理至少需要两个节点")
	}
	indexes := map[ChainHop]int{}
	for i, n := range nodes {
		indexes[n.ChainHop()] = i
	}
	seen := map[ChainHop]bool{}
	previous := ""
	for i, hop := range chain.Hops {
		idx, ok := indexes[hop]
		if !ok || hop.Key == "" {
			return fmt.Errorf("链路第 %d 跳不可用，请先断开链路", i+1)
		}
		if seen[hop] {
			return errors.New("链路中不能重复使用同一节点")
		}
		seen[hop] = true
		node := &nodes[idx]
		node.Config = maps.Clone(node.Config)
		if node.Config == nil {
			node.Config = map[string]any{}
		}
		if previous == "" {
			delete(node.Config, "dialer-proxy")
		} else {
			node.Config["dialer-proxy"] = previous
		}
		previous = node.Name
	}
	return nil
}

func (e *Engine) SetChain(chain ProxyChain) error {
	chain.Hops = slices.Clone(chain.Hops)
	return e.EditSettings(func(s *Settings) { s.Chain = chain })
}
