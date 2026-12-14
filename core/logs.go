package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// logCapacity is how many lines each source keeps in memory for the UI.
const logCapacity = 500

// LogEntry is one line shown in the log view.
type LogEntry struct {
	Time    time.Time
	Source  string // "core" or "gui"
	Level   string
	Message string
}

// Line renders the entry the way the log view displays it.
func (e LogEntry) Line() string {
	stamp := e.Time.Format("15:04:05")
	if e.Time.IsZero() {
		return fmt.Sprintf("[%s] %s", e.Level, e.Message)
	}
	if e.Level == "" {
		return fmt.Sprintf("%s %s", stamp, e.Message)
	}
	return fmt.Sprintf("%s %-7s %s", stamp, strings.ToUpper(e.Level), e.Message)
}

// LogStore keeps the tail of the GUI and core logs. Core lines arrive from the
// RESTful /logs stream; GUI lines are written by GClash itself.
//
// Because the core is a child process, its stdout is already mirrored into
// mihomo.log; the /logs subscription is what gives the UI structured lines with
// levels, while the file is the fallback after a crash.
type LogStore struct {
	mu       sync.Mutex
	gui      []LogEntry
	core     []LogEntry
	path     string
	file     *os.File
	revision uint64
}

// NewLogStore prepares a store that also appends GUI lines to gui.log.
func NewLogStore(dir string) *LogStore {
	store := &LogStore{path: filepath.Join(dir, "gui.log")}
	if err := os.MkdirAll(dir, 0o755); err == nil {
		if file, err := os.OpenFile(store.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			store.file = file
		}
	}
	return store
}

// Path reports the GUI log file.
func (s *LogStore) Path() string { return s.path }

// Close releases the log file.
func (s *LogStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}

// AddGUI records a line produced by GClash itself.
func (s *LogStore) AddGUI(level, message string) {
	s.appendLog(&s.gui, LogEntry{Time: time.Now(), Source: "gui", Level: level, Message: message})
}

// AddCore records a line received from the core.
func (s *LogStore) AddCore(level, message string) {
	s.appendLog(&s.core, LogEntry{Time: time.Now(), Source: "core", Level: level, Message: message})
}

// addCoreAt records a core line that carries its own timestamp, which is what
// the file tail produces.
func (s *LogStore) addCoreAt(when time.Time, level, message string) {
	s.appendLog(&s.core, LogEntry{Time: when, Source: "core", Level: level, Message: message})
}

func (s *LogStore) appendLog(sink *[]LogEntry, entry LogEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*sink = append(*sink, entry)
	if len(*sink) > logCapacity {
		(*sink)[0] = LogEntry{}
		*sink = (*sink)[len(*sink)-logCapacity:]
	}
	s.revision++
	if s.file != nil && entry.Source == "gui" {
		fmt.Fprintf(s.file, "%s %-7s %s\n", entry.Time.Format("2006-01-02T15:04:05.000"), strings.ToUpper(entry.Level), entry.Message)
	}
}

// Stats lets the UI detect new lines even when a full buffer replaces its
// oldest entry, without copying and sorting the log on every frame.
func (s *LogStore) Stats() (coreLines, guiLines int, revision uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.core), len(s.gui), s.revision
}

// Lines returns the recent lines of one source ("core", "gui" or "all").
func (s *LogStore) Lines(source string) []LogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch source {
	case "core":
		return append([]LogEntry(nil), s.core...)
	case "gui":
		return append([]LogEntry(nil), s.gui...)
	}
	merged := make([]LogEntry, 0, len(s.core)+len(s.gui))
	merged = append(merged, s.gui...)
	merged = append(merged, s.core...)
	// Both sources write into the same view, so the merge has to be
	// chronological; seeded core lines carry times from before the GUI start.
	sort.SliceStable(merged, func(a, b int) bool {
		return merged[a].Time.Before(merged[b].Time)
	})
	return merged
}

// Clear drops the in-memory lines of both sources.
func (s *LogStore) Clear() {
	s.mu.Lock()
	s.gui, s.core = nil, nil
	s.revision++
	s.mu.Unlock()
}

// CoreTail reports the last lines of the core log file, which is what remains
// after a crash that killed the child process.
func (s *LogStore) CoreTail(limit int) ([]LogEntry, error) {
	return tailFile(filepath.Join(filepath.Dir(s.path), "mihomo.log"), limit)
}

// tailFile reads the last lines of a log file.
func tailFile(path string, limit int) ([]LogEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	entries := make([]LogEntry, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		entries = append(entries, LogEntry{Source: "core", Message: line})
	}
	return entries, nil
}

// LogLevelFor maps the settings value to the query parameter the core expects.
func LogLevelFor(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return "debug"
	case "info":
		return "info"
	case "warning", "warn":
		return "warning"
	case "error":
		return "error"
	case "silent":
		return "silent"
	}
	return "info"
}

// Logs subscribes to the core log stream. mihomo writes one JSON object per
// line and keeps the connection open, so the caller cancels the context.
func (c *Client) Logs(ctx context.Context, level string, report func(level, message string)) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/logs?level="+LogLevelFor(level), nil)
	if err != nil {
		return err
	}
	if c.secret != "" {
		request.Header.Set("Authorization", "Bearer "+c.secret)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return &APIError{Status: response.StatusCode, Body: "logs stream"}
	}
	decoder := json.NewDecoder(response.Body)
	for {
		var entry struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
		}
		if err := decoder.Decode(&entry); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
		if strings.TrimSpace(entry.Payload) == "" {
			continue
		}
		report(strings.ToLower(entry.Type), entry.Payload)
	}
}
