package core

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const maxSubscriptionSize = 4 << 20

// Import a snapshot. Editing or deleting it never writes to the original file.
func ReadLocalYAML(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := readDocument(f, maxSubscriptionSize)
	return string(data), err
}

func (sub Subscription) UpdateMinutes() int {
	if sub.IntervalMinutes > 0 {
		return sub.IntervalMinutes
	}
	return sub.Interval * 60
}

func (sub Subscription) RefreshInterval() time.Duration {
	minutes := sub.UpdateMinutes()
	if minutes > 0 && sub.FollowInterval && sub.ServerInterval > 0 {
		return time.Duration(sub.ServerInterval) * time.Hour
	}
	return time.Duration(minutes) * time.Minute
}

func (sub Subscription) FetchTimeout() time.Duration {
	if sub.Timeout > 0 && sub.Timeout <= 300 {
		return time.Duration(sub.Timeout) * time.Second
	}
	return subscriptionFetchTimeout
}

func (sub Subscription) sameRequest(prev Subscription) bool {
	return sub.URL == prev.URL && sub.LocalYAML == prev.LocalYAML &&
		sub.UserAgent == prev.UserAgent && sub.DownloadMode == prev.DownloadMode &&
		sub.Timeout == prev.Timeout && sub.UpdatedAt.Equal(prev.UpdatedAt) && maps.Equal(sub.Renames, prev.Renames)
}

var errStaleSubscription = errors.New("订阅已变更，请重新打开后重试")

func validHTTP(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

// SaveSubscription edits only user-owned metadata. A new source is fetched
// before taking the transaction lock, so a bad URL never replaces a good one.
func (e *Engine) SaveSubscription(ctx context.Context, edit Subscription) (string, error) {
	edit.Name = strings.TrimSpace(edit.Name)
	edit.URL = strings.TrimSpace(edit.URL)
	edit.UserAgent = strings.TrimSpace(edit.UserAgent)
	if edit.LocalYAML != "" {
		if edit.URL != "" {
			return "", errors.New("本地订阅不能同时指定远程地址")
		}
		if len(edit.LocalYAML) > maxSubscriptionSize {
			return "", errors.New("本地 YAML 超过 4 MiB 限制")
		}
		edit.IntervalMinutes = 0
		edit.Interval, edit.Timeout, edit.FollowInterval, edit.UserAgent, edit.DownloadMode = 0, 0, false, "", ""
		if edit.Name == "" {
			edit.Name = "本地 YAML"
		}
	} else {
		if !validHTTP(edit.URL) {
			return "", errors.New("请填写有效的 HTTP(S) 订阅地址")
		}
		if edit.Interval < 0 || edit.Interval > 8760 || edit.IntervalMinutes < 0 || edit.IntervalMinutes > 525600 ||
			edit.Timeout < 0 || edit.Timeout > 300 || strings.ContainsAny(edit.UserAgent, "\r\n") {
			return "", errors.New("请检查更新间隔、超时或 User-Agent")
		}
		if edit.IntervalMinutes > 0 {
			edit.Interval = 0
			if edit.IntervalMinutes%60 == 0 {
				edit.Interval, edit.IntervalMinutes = edit.IntervalMinutes/60, 0
			}
		}
		switch edit.DownloadMode {
		case "", "direct", "proxy":
		default:
			return "", errors.New("无效的下载方式")
		}
	}
	create := edit.ID == ""
	var prev Subscription
	if create {
		edit.ID = newID()
	} else {
		var ok bool
		prev, ok = e.store.subscriptionForRefresh(edit.ID)
		if !ok {
			return "", errStaleSubscription
		}
		edit.Renames = prev.Renames
	}
	replace := create || edit.URL != prev.URL || edit.LocalYAML != prev.LocalYAML
	var doc parsedSubscription
	var file string
	var info SubscriptionUserInfo
	if replace {
		var err error
		doc, file, info, err = e.downloadSubscription(ctx, edit)
		if err != nil {
			return "", err
		}
	}
	err := e.UpdateConfig(func(draft *Store) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if create {
			if _, err := draft.AddSubscription(Subscription{ID: edit.ID, URL: edit.URL, Name: edit.Name}); err != nil {
				return err
			}
		}
		if err := draft.Update(func(state *State) error {
			i := slices.IndexFunc(state.Subscriptions, func(s Subscription) bool { return s.ID == edit.ID })
			if i < 0 || (!create && !state.Subscriptions[i].sameRequest(prev)) {
				return errStaleSubscription
			}
			sub := &state.Subscriptions[i]
			if replace && edit.Name == prev.Name && (prev.Name == prev.FileName || prev.Name == SubscriptionName(prev.URL)) {
				edit.Name = ""
			}
			sub.Name, sub.Description, sub.URL, sub.LocalYAML = edit.Name, edit.Description, edit.URL, edit.LocalYAML
			if sub.Name == "" {
				sub.Name = SubscriptionName(edit.URL)
				if !replace && sub.FileName != "" {
					sub.Name = sub.FileName
				}
			}
			sub.Interval, sub.IntervalMinutes, sub.FollowInterval = edit.Interval, edit.IntervalMinutes, edit.FollowInterval
			sub.UserAgent, sub.Timeout, sub.DownloadMode = edit.UserAgent, edit.Timeout, edit.DownloadMode
			sub.UseProxy = edit.DownloadMode == "proxy"
			if replace {
				sub.FileName = ""
			}
			return nil
		}); err != nil {
			return err
		}
		if replace {
			return draft.replaceSubscriptionDocument(edit.ID, doc, file, &info)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return edit.ID, nil
}

func (e *Engine) MoveSubscription(id string, delta int) error {
	return e.UpdateConfig(func(draft *Store) error {
		return draft.Update(func(s *State) error {
			i := slices.IndexFunc(s.Subscriptions, func(sub Subscription) bool { return sub.ID == id })
			j := i + delta
			if i < 0 || j < 0 || j >= len(s.Subscriptions) {
				return errStaleSubscription
			}
			defer s.switchProfile(s.ActiveProfiles())
			s.Subscriptions[i], s.Subscriptions[j] = s.Subscriptions[j], s.Subscriptions[i]
			return nil
		})
	})
}
