package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// UpdateConfig edits a private copy. Use only the supplied draft in edit.
// Store readers continue to see the committed profile during validation.
func (e *Engine) UpdateConfig(edit func(*Store) error) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	return e.changeConfig(edit, false, nil)
}

// lifecycleMu serializes the core, saveMu prevents a concurrent UI write
// getting lost between the snapshot and publication. Release it before
// selection restoration, which can itself save repaired preferences.
func (e *Engine) changeConfig(edit func(*Store) error, restart bool, override *Settings) error {
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	e.store.saveMu.Lock()
	state := e.store.Snapshot()
	if edit != nil {
		draft := &Store{state: state, draft: true, hasRecordTraffic: true}
		if err := edit(draft); err != nil {
			e.store.saveMu.Unlock()
			return err
		}
		state = draft.state
	}
	settings := state.Settings
	if override != nil {
		settings = *override
	}
	if settings.Tun && e.Enabled && e.tunComponent != nil && !e.tunComponent.ready() {
		settings.Tun = false
	}
	err := e.activateConfig(state, settings, edit != nil, restart)
	// At login a missing or unusable helper should not prevent ordinary proxy use.
	if err != nil && edit == nil && override == nil && settings.Tun && e.tunComponent != nil && !e.ProcessAlive() && e.lifecycle.Err() == nil {
		e.Log("error", "TUN 启动失败，恢复普通代理：%v", err)
		settings.Tun = false
		err = e.activateConfig(state, settings, edit != nil, restart)
	}
	e.store.saveMu.Unlock()
	if err != nil {
		e.setError(err)
		return err
	}
	e.traffic.SetEnabled(settings.RecordTraffic)
	e.routingRevision.Add(1)
	e.configRevision.Add(1)
	if e.Enabled {
		client := e.Client()
		e.watchStreams(client)
		e.restoreSelections(e.lifecycle, client, settings)
	}
	return nil
}

func (e *Engine) validateConfig(settings Settings, path string) error {
	if !e.Enabled {
		return nil
	}
	binary, err := ResolveBinary(settings.CoreBinary, e.store.Dir())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.lifecycle, 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "-t", "-d", e.store.Dir(), "-f", path)
	prepareProcess(command)
	tail := &tailBuffer{}
	command.Stdout, command.Stderr = tail, tail
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("配置校验未完成：%w", ctx.Err())
		}
		return fmt.Errorf("mihomo 配置校验失败：%w\n%s", err, tail.tail())
	}
	return ctx.Err()
}

// Keep config.yaml as the last working file until the candidate is live.
// The same temporary file is checked, loaded and atomically renamed.
func (e *Engine) activateConfig(state State, settings Settings, persist, restart bool) (err error) {
	client, err := e.clientFor(settings)
	if err != nil {
		return err
	}
	previous := e.store.SettingsSnapshot()
	previous.Tun = e.tunActive
	oldClient, oldPath := e.Client(), e.ConfigPath()
	oldBridge := e.bridge
	if oldBridge != nil {
		next := *oldBridge
		e.bridge = &next
	}
	live, changed := e.ProcessAlive(), false
	oldProcess := e.proc
	defer func() {
		if err == nil {
			return
		}
		e.bridge = oldBridge
		if changed && e.lifecycle.Err() == nil {
			if !live {
				err = errors.Join(err, e.stopCore())
			} else if restoreErr := e.restoreConfig(previous, oldClient, oldPath, oldProcess != e.proc); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("恢复上次配置失败：%w", restoreErr))
			}
		}
	}()
	runtime := state
	runtime.Settings = settings
	config, tmp, err := e.stageConfig(runtime)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err = e.validateConfig(settings, tmp); err != nil {
		// Still expose the first rendered configuration for diagnostics
		// when no binary has been installed. Never replace a working file.
		if _, missing := errors.AsType[*BinaryMissingError](err); missing && !persist && oldPath == "" {
			if _, statErr := os.Stat(filepath.Join(e.store.Dir(), "config.yaml")); errors.Is(statErr, os.ErrNotExist) {
				_, _ = e.publishConfig(config, tmp)
			}
		}
		return err
	}
	if e.Enabled {
		ctx, cancel := context.WithTimeout(e.lifecycle, 30*time.Second)
		defer cancel()
		e.Log("info", "应用配置：模式 %s，混合端口 %d", settings.Mode, settings.MixedPort)
		controllerChanged := live && (oldClient.Address() != client.Address() || oldClient.Secret() != client.Secret())
		deviceChanged := live && e.tunComponent != nil && (settings.Tun != (e.proc.tunSession != nil) ||
			settings.Tun && (!e.tunActive || e.proc.tunIPv6 != settings.IPv6))
		if live && (restart || controllerChanged || previous.CoreBinary != settings.CoreBinary || deviceChanged) {
			changed = true
			if err := e.stopChild(); err != nil {
				return err
			}
		}
		if e.ProcessAlive() {
			force := e.appliedPort != settings.MixedPort || previous.AllowLan != settings.AllowLan || previous.Network.ports() != settings.Network.ports()
			if err := client.ReplaceConfigs(ctx, tmp, force); err != nil {
				if e.lifecycle.Err() != nil {
					return e.lifecycle.Err()
				}
				// A rejected PUT leaves the old process serving its old config.
				// A transport failure is ambiguous, so reapply the saved file.
				_, rejected := errors.AsType[*APIError](err)
				changed = !rejected
				return fmt.Errorf("重载配置失败：%w", err)
			}
			changed = true
			if err := e.waitAPI(ctx, client); err != nil {
				return err
			}
		} else {
			changed = true
			if err := e.start(ctx, client, tmp, settings); err != nil {
				return err
			}
		}
		if settings.Network.ports() != [4]int{} || previous.Network.ports() != settings.Network.ports() {
			liveConfig, err := client.Configs(ctx)
			if err != nil {
				return err
			}
			if settings.Network.ports() != [4]int{liveConfig.HTTP, liveConfig.SOCKS, liveConfig.Redir, liveConfig.TProxy} {
				return errors.New("内核未能应用独立端口，请检查端口占用和平台支持")
			}
		}
		e.syncTunState(ctx, client, settings.Tun)
		if settings.Tun && e.tunComponent != nil && !e.tunActive {
			return errors.New("内核未能接管 TUN 网卡，请检查内核版本和日志")
		}
		if err := e.applySystemProxy(settings); err != nil {
			return err
		}
	}
	return e.commitConfig(state, settings, persist, config, tmp, client)
}

func (e *Engine) commitConfig(state State, settings Settings, persist bool, config runtimeConfig, tmp string, client *Client) error {
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	if persist {
		if err := saveState(e.store.path, state); err != nil {
			return err
		}
	}
	if _, err := e.publishConfig(config, tmp); err != nil {
		if persist {
			return errors.Join(err, e.store.save())
		}
		return err
	}
	if persist {
		e.store.mu.Lock()
		e.store.state, e.store.matchTarget = state, ""
		e.store.mu.Unlock()
	}
	e.mu.Lock()
	e.client, e.lastError = client, ""
	if e.Enabled {
		e.appliedPort = settings.MixedPort
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) restoreConfig(settings Settings, client *Client, path string, restart bool) error {
	ctx, cancel := context.WithTimeout(e.lifecycle, 30*time.Second)
	defer cancel()
	if restart || !e.ProcessAlive() || client.ReplaceConfigs(ctx, path, true) != nil || e.waitAPI(ctx, client) != nil {
		_ = e.stopChild()
		if err := e.start(ctx, client, path, settings); err != nil {
			return err
		}
	}
	e.syncTunState(ctx, client, settings.Tun)
	e.watchStreams(client)
	// PATCH-mode changes and manual selections may be newer than config.yaml.
	modeErr := client.PatchConfigs(ctx, map[string]any{"mode": settings.Mode})
	if proxies, err := client.Proxies(ctx); err == nil {
		e.restorePass(ctx, client, selectionRequests(settings), make(map[string]bool), proxies, nil)
	}
	return errors.Join(modeErr, e.applySystemProxy(settings))
}
