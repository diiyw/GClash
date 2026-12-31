// Package desktop owns the GClash engine and background work across UI windows.
package desktop

import (
	"context"
	"errors"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"time"

	"gclash/core"
)

// The generated Onix registry creates a fresh, zero-value Mod per window.
// Only the desktop process shares a session. Standalone module runtimes own
// their own session and release it when the module is destroyed.
var current *Session

type Session struct {
	Store           *core.Store
	Engine          *core.Engine
	ctx             context.Context
	cancel          context.CancelFunc
	Quit            func()
	MinimizeOnClose bool
	detached        atomic.Bool

	// Tray actions and window updates both run on the Onix UI thread.
	TrayChanged  bool
	TrayError    string
	SettingsTask *SettingsTask

	Started        bool
	CoreVersion    string
	TunResult      chan error
	TunProgress    string
	Installing     bool
	InstallResults chan InstallResult
	FetchResults   chan FetchResult
}

// Attach returns the desktop session, or a private one for a standalone UI.
func Attach() (*Session, error) {
	if current != nil {
		current.detached.Store(false)
		return current, nil
	}
	store, err := core.Open("")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		Store: store, Engine: core.NewEngine(store), ctx: ctx, cancel: cancel,
		InstallResults: make(chan InstallResult, 1), FetchResults: make(chan FetchResult, 8),
	}
	go s.maintain()
	return s, nil
}

func (s *Session) maintain() {
	guard := time.NewTicker(10 * time.Second)
	defer guard.Stop()
	backup := time.NewTicker(5 * time.Minute)
	defer backup.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-guard.C:
			s.Engine.GuardSystemProxy()
		case now := <-backup.C:
			go s.Engine.BackupIfDue(s.ctx, now)
		}
	}
}

// Start binds successive windows to the same engine on the UI thread.
// Call Stop once the application event loop has stopped.
func Start(tray bool, quit func()) (*Session, error) {
	if current != nil {
		return nil, errors.New("gclash: desktop already running")
	}
	s, err := Attach()
	if err != nil {
		return nil, err
	}
	s.MinimizeOnClose, s.Quit = !tray, quit
	current = s
	return s, nil
}

func (s *Session) Stop() error {
	if s != current {
		return nil
	}
	current = nil
	return s.shutdown()
}

// Detach releases a standalone UI's engine. The desktop keeps its engine
// until the event loop exits, even after the last window closes.
func (s *Session) Detach() error {
	if s == current {
		s.detached.Store(true)
		return nil
	}
	return s.shutdown()
}

// TrimIdleMemory drops temporary configuration and download buffers after
// a tray action or background refresh. No UI frame is needed to trigger it.
func (s *Session) TrimIdleMemory() {
	if s.detached.Load() {
		// Pooled JSON and texture buffers can survive one collection.
		// FreeOSMemory runs a second one before returning idle pages.
		runtime.GC()
		debug.FreeOSMemory()
	}
}

func (s *Session) shutdown() error {
	s.cancel()
	return s.Engine.Shutdown()
}

// Keep subscription and rule refreshes running even without a window.
func (s *Session) RefreshSources() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		updated, failed := s.Engine.RefreshDueSubscriptions(time.Now())
		rules, ruleFailed := s.Engine.RefreshDueRuleSources(time.Now())
		if updated+failed+rules+ruleFailed > 0 {
			s.TrimIdleMemory()
			select {
			case s.FetchResults <- FetchResult{Name: "自动更新", Nodes: updated + rules}:
			default: // No window may be draining notifications.
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type InstallResult struct {
	Err      error
	ApplyErr error
	Version  string
}

// FetchResult reports one finished subscription refresh.
type FetchResult struct {
	Name  string
	Nodes int
	Err   error
}

// StartInstall applies the downloaded core even if its window has closed.
func (s *Session) StartInstall() bool {
	if s.Installing {
		return false
	}
	installer := s.Engine.Installer()
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Minute)
	if !installer.Start(ctx) {
		cancel()
		return false
	}
	s.Installing = true
	go func() {
		defer cancel()
		result := InstallResult{Err: installer.Wait(ctx)}
		if result.Err == nil && !installer.Status().Failed {
			result.Version, _ = s.Engine.DetectVersion()
			result.ApplyErr = s.Engine.Apply()
		}
		s.TrimIdleMemory()
		s.InstallResults <- result
	}()
	return true
}

// Operation identifies the action that owns the settings progress dialog.
type Operation int

const (
	SaveSettings Operation = iota
	RestartCore
)

type SettingsTask struct {
	Kind     Operation
	Run      func() error
	OnFinish func(error)
	Done     <-chan error
}

// StartSettingsTask is called on the UI thread by either the tray or the window.
// The task captures a form snapshot, so retry also works after a window reopen.
func (s *Session) StartSettingsTask(task SettingsTask, wake func()) {
	if s.SettingsTask != nil {
		return
	}
	done := make(chan error, 1)
	task.Done = done
	s.SettingsTask = &task
	go func() {
		done <- task.Run()
		if wake != nil {
			wake()
		}
	}()
}
