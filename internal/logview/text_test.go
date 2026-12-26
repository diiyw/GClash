package logview

import (
	"strings"
	"testing"
	"time"

	"gclash/core"
)

func TestFormatLogLevels(t *testing.T) {
	var view Text
	now := time.Now()
	entries := []core.LogEntry{
		{Time: now, Level: "warning", Message: "连接超时"},
		{Time: now, Message: "没有等级"},
		{Level: "info", Message: "代理已切换"},
		{Time: now, Level: "error", Message: "请求失败"},
	}
	value := view.Format(entries)
	levels := []string{"WARNING", "info", "ERROR"}
	if len(view.spans) != len(levels) {
		t.Fatalf("unexpected log spans: %v", view.spans)
	}
	for i, span := range view.spans {
		if got := value[span.Start:span.End]; got != levels[i] {
			t.Fatalf("span %d covers %q, want %q", i, got, levels[i])
		}
		for _, previous := range view.spans[:i] {
			if previous.Color == span.Color {
				t.Fatalf("level %s shares a color with an earlier level", levels[i])
			}
		}
	}
}

func TestLogTailKeepsSpansAligned(t *testing.T) {
	var view Text
	entries := make([]core.LogEntry, 401)
	entries[0] = core.LogEntry{Level: "error", Message: "discard"}
	entries[1] = core.LogEntry{Level: "info", Message: "first visible entry"}
	value := view.Format(entries)
	if !strings.HasPrefix(value, entries[1].Line()) || len(view.spans) != 1 || view.spans[0].Start != 1 {
		t.Fatal("the first visible entry must also have the first color span")
	}
	if view.Format(nil) != "" || len(view.spans) != 0 {
		t.Fatal("emptying the log should clear formatting")
	}
}
