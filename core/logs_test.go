package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestShutdownClosesGUILog(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	file := engine.Logs().file
	if file == nil {
		t.Fatal("GUI log was not opened")
	}
	if err := engine.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("GUI log after shutdown: got %v, want a closed file", err)
	}
}

// TestLogStoreKeepsBothSources checks ordering, filtering and the cap.
func TestLogStoreKeepsBothSources(t *testing.T) {
	dir := t.TempDir()
	store := NewLogStore(dir)
	defer store.Close()
	store.addCoreAt(time.Now().Add(-2*time.Second), "info", "启动完成")
	store.addCoreAt(time.Now().Add(-time.Second), "warning", "节点超时")
	store.AddGUI("info", "应用配置")
	store.AddGUI("error", "启动失败")

	merged := store.Lines("all")
	if len(merged) != 4 {
		t.Fatalf("all lines = %d, want 4", len(merged))
	}
	// Chronological: the core lines predate the GUI ones.
	if merged[0].Source != "core" || merged[3].Source != "gui" {
		t.Fatalf("unexpected order: %#v", merged)
	}
	if got := len(store.Lines("core")); got != 2 {
		t.Fatalf("core lines = %d", got)
	}
	if got := len(store.Lines("gui")); got != 2 {
		t.Fatalf("gui lines = %d", got)
	}
	// The GUI log has to reach the file backend as well.
	store.Close()
	data, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "应用配置") || !strings.Contains(string(data), "ERROR") {
		t.Fatalf("gui.log is missing lines:\n%s", data)
	}
}

// TestLogStoreCapsHistory keeps memory bounded over a long session.
func TestLogStoreCapsHistory(t *testing.T) {
	store := NewLogStore(t.TempDir())
	defer store.Close()
	for index := 0; index < logCapacity+50; index++ {
		store.AddCore("info", "line")
	}
	if got := len(store.Lines("core")); got != logCapacity {
		t.Fatalf("kept %d lines, want %d", got, logCapacity)
	}
	_, _, revision := store.Stats()
	store.AddCore("info", "latest")
	if lines, gui, next := store.Stats(); lines != logCapacity || gui != 0 || next == revision {
		t.Fatalf("full buffer update: core=%d gui=%d revision=%d -> %d", lines, gui, revision, next)
	}
	store.Clear()
	if got := len(store.Lines("all")); got != 0 {
		t.Fatalf("clear left %d lines", got)
	}
}

// TestLogEntryLine renders the format the window shows.
func TestLogEntryLine(t *testing.T) {
	stamp := time.Date(2026, 10, 27, 16, 44, 26, 0, time.UTC)
	entry := LogEntry{Time: stamp, Level: "info", Message: "RESTful API listening"}
	line := entry.Line()
	if !strings.HasPrefix(line, "16:44:26 INFO") || !strings.HasSuffix(line, "RESTful API listening") {
		t.Fatalf("line = %q", line)
	}
	// A seeded file line without a timestamp still has to render.
	plain := LogEntry{Level: "warning", Message: "未解析时间"}
	if got := plain.Line(); !strings.Contains(got, "warning") || !strings.Contains(got, "未解析时间") {
		t.Fatalf("line = %q", got)
	}
}

// TestParseCoreLogLine reads the logrus text format mihomo writes.
func TestParseCoreLogLine(t *testing.T) {
	line := `time="2026-10-27T16:44:26.123456789+08:00" level=warning msg="[TCP] dial failed: connection refused" error="dial tcp"`
	when, level, message := parseCoreLogLine(line)
	if level != "warning" {
		t.Fatalf("level = %q", level)
	}
	if message != "[TCP] dial failed: connection refused" {
		t.Fatalf("message = %q", message)
	}
	if when.IsZero() || when.Year() != 2026 {
		t.Fatalf("time = %v", when)
	}
	// An unstructured line keeps its text.
	_, level, message = parseCoreLogLine("plain text without fields")
	if level != "" || message != "plain text without fields" {
		t.Fatalf("level = %q message = %q", level, message)
	}
}

// TestCoreTailReadsLogFile seeds the view from mihomo.log after a restart.
func TestCoreTailReadsLogFile(t *testing.T) {
	dir := t.TempDir()
	store := NewLogStore(dir)
	defer store.Close()
	content := strings.Join([]string{
		`time="2026-10-27T16:44:26+08:00" level=info msg="first"`,
		`time="2026-10-27T16:44:27+08:00" level=info msg="second"`,
		``,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "mihomo.log"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := store.CoreTail(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("tail returned %d entries", len(entries))
	}
	if entries[1].Message != `time="2026-10-27T16:44:27+08:00" level=info msg="second"` {
		t.Fatalf("unexpected entry %q", entries[1].Message)
	}
}

// TestClientLogsStream reads the /logs event stream the same way the engine
// does, including the level filter and the bearer token.
func TestClientLogsStream(t *testing.T) {
	var token, query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token = r.Header.Get("Authorization")
		query = r.URL.Query().Get("level")
		flusher := w.(http.Flusher)
		for _, line := range []string{
			`{"type":"info","payload":"RESTful API listening"}`,
			`{"type":"warning","payload":"dial failed"}`,
			`{"type":"","payload":""}`,
		} {
			_, _ = w.Write([]byte(line + "\n"))
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type pair struct{ level, message string }
	var seen []pair
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = client.Logs(ctx, "warning", func(level, message string) {
			seen = append(seen, pair{level, message})
			if len(seen) == 2 {
				cancel()
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the log stream never reported")
	}
	if query != "warning" {
		t.Fatalf("level query = %q", query)
	}
	if token != "Bearer s3cret" {
		t.Fatalf("authorization = %q", token)
	}
	if len(seen) != 2 || seen[1].level != "warning" || seen[1].message != "dial failed" {
		t.Fatalf("unexpected entries %#v", seen)
	}
}

// TestLogLevelFor maps UI values onto the API parameters.
func TestLogLevelFor(t *testing.T) {
	cases := map[string]string{
		"debug": "debug", "info": "info", "warning": "warning",
		"WARN": "warning", "error": "error", "silent": "silent", "": "info",
	}
	for input, want := range cases {
		if got := LogLevelFor(input); got != want {
			t.Fatalf("LogLevelFor(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestEngineRecordsGUIEvents checks the engine writes its own actions to the
// log, which is what the GUI source shows.
func TestEngineRecordsGUIEvents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the system proxy backend is not exercised here")
	}
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.SetMode(ModeGlobal); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetSystemProxy(false); err != nil {
		t.Fatal(err)
	}
	lines := engine.Logs().Lines("gui")
	if len(lines) < 2 {
		t.Fatalf("engine logged %d gui lines", len(lines))
	}
	var text strings.Builder
	for _, line := range lines {
		text.WriteString(line.Line())
		text.WriteString("\n")
	}
	if !strings.Contains(text.String(), "切换代理模式：global") {
		t.Fatalf("mode change was not logged:\n%s", text.String())
	}
	if !strings.Contains(text.String(), "系统代理：关闭") {
		t.Fatalf("system proxy change was not logged:\n%s", text.String())
	}
}
