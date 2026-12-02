package log

import (
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"testing"
	"time"
)

func TestReplaceAttr(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		groups  []string
		attr    slog.Attr
		wantKey string
		// assert inspects the returned attr beyond its key.
		assert func(t *testing.T, got slog.Attr)
	}{
		{
			name:    "non-empty groups returns attr unchanged",
			groups:  []string{"nested"},
			attr:    slog.Time(slog.TimeKey, testTime()),
			wantKey: slog.TimeKey,
		},
		{
			name:    "time key is renamed",
			groups:  nil,
			attr:    slog.Time(slog.TimeKey, testTime()),
			wantKey: "@timestamp",
			assert: func(t *testing.T, got slog.Attr) {
				if got.Value.Kind() != slog.KindTime {
					t.Errorf("value kind = %v, want time (value should be preserved)", got.Value.Kind())
				}
			},
		},
		{
			name:    "message key is renamed",
			groups:  nil,
			attr:    slog.String(slog.MessageKey, "hello"),
			wantKey: "message",
			assert: func(t *testing.T, got slog.Attr) {
				if got.Value.String() != "hello" {
					t.Errorf("value = %q, want hello", got.Value.String())
				}
			},
		},
		{
			name:    "a slog.Level, as a handler gives it, is grouped and lowercased",
			groups:  nil,
			attr:    slog.Any(slog.LevelKey, slog.LevelInfo),
			wantKey: "log",
			assert: func(t *testing.T, got slog.Attr) {
				if got.Value.Kind() != slog.KindGroup {
					t.Fatalf("value kind = %v, want group", got.Value.Kind())
				}
				group := got.Value.Group()
				if len(group) != 1 {
					t.Fatalf("group length = %d, want 1 (%v)", len(group), group)
				}
				if group[0].Key != "level" {
					t.Errorf("group key = %q, want level", group[0].Key)
				}
				if group[0].Value.String() != "info" {
					t.Errorf("group level value = %q, want info", group[0].Value.String())
				}
			},
		},
		{
			name:    "a slog.Level between levels is lowercased",
			groups:  nil,
			attr:    slog.Any(slog.LevelKey, slog.LevelWarn+2),
			wantKey: "log",
			assert: func(t *testing.T, got slog.Attr) {
				group := got.Value.Group()
				if len(group) != 1 || group[0].Value.String() != "warn+2" {
					t.Errorf("group = %v, want single level=warn+2", group)
				}
			},
		},
		{
			// The level of the group returned, handed back with no groups: grouped again, it would
			// be handed back again.
			name:    "a string level returns attr unchanged",
			groups:  nil,
			attr:    slog.String(slog.LevelKey, "info"),
			wantKey: slog.LevelKey,
			assert: func(t *testing.T, got slog.Attr) {
				if got.Value.Kind() != slog.KindString || got.Value.String() != "info" {
					t.Errorf("value = %v, want the string info", got.Value)
				}
			},
		},
		{
			name:    "a level of another type returns attr unchanged",
			groups:  nil,
			attr:    slog.Int(slog.LevelKey, 4),
			wantKey: slog.LevelKey,
			assert: func(t *testing.T, got slog.Attr) {
				if got.Value.Kind() == slog.KindGroup {
					t.Error("a level of another type should not be grouped")
				}
			},
		},
		{
			name:    "unknown key returns attr unchanged",
			groups:  nil,
			attr:    slog.String("custom", "value"),
			wantKey: "custom",
			assert: func(t *testing.T, got slog.Attr) {
				if got.Value.String() != "value" {
					t.Errorf("value = %q, want value", got.Value.String())
				}
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := ReplaceAttr(testCase.groups, testCase.attr)
			if got.Key != testCase.wantKey {
				t.Errorf("ReplaceAttr key = %q, want %q", got.Key, testCase.wantKey)
			}
			if testCase.assert != nil {
				testCase.assert(t, got)
			}
		})
	}
}

func testTime() time.Time {
	return time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC)
}

// TestReplaceAttrInHandler holds what a JSON handler writes with ReplaceAttr to ECS's names: the
// level as log.level, lowercased, the message as message and the time as @timestamp.
func TestReplaceAttrInHandler(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		level     slog.Level
		wantLevel string
	}{
		{name: "info", level: slog.LevelInfo, wantLevel: "info"},
		{name: "error", level: slog.LevelError, wantLevel: "error"},
		{name: "a level between", level: slog.LevelWarn + 2, wantLevel: "warn+2"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var buffer bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: ReplaceAttr}))
			logger.Log(t.Context(), testCase.level, "hello")

			var line map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(buffer.Bytes()), &line); err != nil {
				t.Fatalf("%s: %v: %s", testCase.name, err, buffer.String())
			}
			logObject, _ := line["log"].(map[string]any)
			if logObject["level"] != testCase.wantLevel {
				t.Errorf("%s: log.level = %v, want %q: %s", testCase.name, logObject["level"], testCase.wantLevel, buffer.String())
			}
			for _, name := range []string{slog.LevelKey, slog.MessageKey, slog.TimeKey} {
				if _, ok := line[name]; ok {
					t.Errorf("%s: %s is written as slog names it: %s", testCase.name, name, buffer.String())
				}
			}
			if line["message"] != "hello" || line["@timestamp"] == nil {
				t.Errorf("%s: message or @timestamp missing: %s", testCase.name, buffer.String())
			}
		})
	}
}
