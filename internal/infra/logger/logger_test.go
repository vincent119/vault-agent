package logger

import (
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vincent119/zlogger"

	"vault-agent/internal/configs"
)

func TestToZloggerConfigPatch_DevelopmentDefaults(t *testing.T) {
	resolved, err := toZloggerConfigPatch("dev", nil).Resolve()
	if err != nil {
		t.Fatalf("ConfigPatch.Resolve() error = %v", err)
	}
	if resolved.Level != "info" || resolved.Format != "console" {
		t.Fatalf("resolved level/format = %q/%q, want info/console", resolved.Level, resolved.Format)
	}
	if !reflect.DeepEqual(resolved.Outputs, []string{"console"}) {
		t.Fatalf("resolved outputs = %v, want [console]", resolved.Outputs)
	}
	if !resolved.AddCaller || !resolved.Development || !resolved.ColorEnabled {
		t.Fatalf("resolved development defaults = caller:%t development:%t color:%t, want all true", resolved.AddCaller, resolved.Development, resolved.ColorEnabled)
	}
}

func TestToZloggerConfigPatch_ProductionOverrides(t *testing.T) {
	config := &configs.LogConfig{
		Level:        "DEBUG",
		Format:       "console",
		Outputs:      []string{"CONSOLE"},
		AddCaller:    true,
		Development:  true,
		ColorEnabled: true,
	}
	resolved, err := toZloggerConfigPatch("prod", config).Resolve()
	if err != nil {
		t.Fatalf("ConfigPatch.Resolve() error = %v", err)
	}
	if resolved.Level != "debug" || resolved.Format != "json" {
		t.Fatalf("resolved level/format = %q/%q, want debug/json", resolved.Level, resolved.Format)
	}
	if resolved.Development || resolved.ColorEnabled {
		t.Fatalf("resolved production flags = development:%t color:%t, want false/false", resolved.Development, resolved.ColorEnabled)
	}
	if !resolved.AddCaller {
		t.Fatal("resolved AddCaller = false, want true")
	}
}

func TestToZloggerConfigPatch_PreservesExplicitFalse(t *testing.T) {
	config := &configs.LogConfig{
		Level:   "info",
		Format:  "console",
		Outputs: []string{"console"},
	}
	resolved, err := toZloggerConfigPatch("dev", config).Resolve()
	if err != nil {
		t.Fatalf("ConfigPatch.Resolve() error = %v", err)
	}
	if resolved.AddCaller || resolved.AddStacktrace || resolved.Development || resolved.ColorEnabled {
		t.Fatalf("resolved explicit false flags = caller:%t stacktrace:%t development:%t color:%t", resolved.AddCaller, resolved.AddStacktrace, resolved.Development, resolved.ColorEnabled)
	}
}

func TestToZloggerConfigPatch_FileOutputUsesDefaultPath(t *testing.T) {
	config := &configs.LogConfig{Level: "info", Format: "json", Outputs: []string{"file"}}
	resolved, err := toZloggerConfigPatch("dev", config).Resolve()
	if err != nil {
		t.Fatalf("ConfigPatch.Resolve() error = %v", err)
	}
	if resolved.LogPath != "./logs" {
		t.Fatalf("resolved LogPath = %q, want ./logs", resolved.LogPath)
	}
	if resolved.FileName != "" {
		t.Fatalf("resolved FileName = %q, want empty date-based name", resolved.FileName)
	}
}

func TestInitLogger_RejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name   string
		config *configs.LogConfig
		want   error
	}{
		{name: "invalid level", config: &configs.LogConfig{Level: "trace", Format: "console", Outputs: []string{"console"}}, want: zlogger.ErrInvalidConfig},
		{name: "duplicate output", config: &configs.LogConfig{Level: "info", Format: "console", Outputs: []string{"console", "console"}}, want: zlogger.ErrInvalidConfig},
		{name: "unsafe file name", config: &configs.LogConfig{Level: "info", Format: "json", Outputs: []string{"file"}, FileName: "../audit.log"}, want: zlogger.ErrUnsafeLogPath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var getterCalls atomic.Int32
			configure := func(patch *zlogger.ConfigPatch) (func() error, error) {
				_, err := patch.Resolve()
				return nil, err
			}
			getter := func() *zlogger.Logger {
				getterCalls.Add(1)
				return zlogger.NewNop()
			}

			lifecycle, err := initLoggerWith("dev", tt.config, configure, getter)
			if !errors.Is(err, tt.want) {
				t.Fatalf("initLoggerWith() error = %v, want errors.Is(%v)", err, tt.want)
			}
			if lifecycle != nil {
				t.Fatal("initLoggerWith() lifecycle is non-nil on failure")
			}
			if getterCalls.Load() != 0 {
				t.Fatalf("logger getter calls = %d, want 0", getterCalls.Load())
			}
		})
	}
}

func TestInitLogger_UsesConfigure(t *testing.T) {
	var configureCalls atomic.Int32
	logger := zlogger.NewNop()
	cleanup := func() error { return nil }
	configure := func(patch *zlogger.ConfigPatch) (func() error, error) {
		configureCalls.Add(1)
		if _, err := patch.Resolve(); err != nil {
			return nil, err
		}
		return cleanup, nil
	}

	lifecycle, err := initLoggerWith("dev", nil, configure, func() *zlogger.Logger { return logger })
	if err != nil {
		t.Fatalf("initLoggerWith() error = %v", err)
	}
	if configureCalls.Load() != 1 {
		t.Fatalf("configure calls = %d, want 1", configureCalls.Load())
	}
	if lifecycle == nil || lifecycle.Logger != logger {
		t.Fatal("initLoggerWith() did not return the configured logger")
	}
}

func TestInitLogger_ConfiguresV110Lifecycle(t *testing.T) {
	lifecycle, err := InitLogger("dev", nil)
	if err != nil {
		t.Fatalf("InitLogger() error = %v", err)
	}
	if lifecycle == nil || lifecycle.Logger == nil {
		t.Fatal("InitLogger() returned an incomplete lifecycle")
	}
	firstErr := lifecycle.Close()
	secondErr := lifecycle.Close()
	if !reflect.DeepEqual(firstErr, secondErr) {
		t.Fatalf("Lifecycle.Close() repeated errors differ: first=%v second=%v", firstErr, secondErr)
	}
}

func TestLoggerLifecycle_CloseSyncsBeforeCleanup(t *testing.T) {
	var mu sync.Mutex
	var events []string
	syncErr := errors.New("sync failed")
	cleanupErr := errors.New("cleanup failed")
	lifecycle := &Lifecycle{
		Logger: zlogger.NewNop(),
		syncLogger: func() error {
			mu.Lock()
			events = append(events, "sync")
			mu.Unlock()
			return syncErr
		},
		cleanup: func() error {
			mu.Lock()
			events = append(events, "cleanup")
			mu.Unlock()
			return cleanupErr
		},
	}

	err := lifecycle.Close()
	if !errors.Is(err, syncErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("Lifecycle.Close() error = %v, want both errors", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(events, []string{"sync", "cleanup"}) {
		t.Fatalf("Lifecycle.Close() events = %v, want [sync cleanup]", events)
	}
}

func TestLoggerLifecycle_CloseIsIdempotent(t *testing.T) {
	var syncCalls atomic.Int32
	var cleanupCalls atomic.Int32
	lifecycle := &Lifecycle{
		Logger: zlogger.NewNop(),
		syncLogger: func() error {
			syncCalls.Add(1)
			return nil
		},
		cleanup: func() error {
			cleanupCalls.Add(1)
			return nil
		},
	}

	const callers = 100
	var wait sync.WaitGroup
	wait.Add(callers)
	for range callers {
		go func() {
			defer wait.Done()
			if err := lifecycle.Close(); err != nil {
				t.Errorf("Lifecycle.Close() error = %v", err)
			}
		}()
	}
	wait.Wait()
	if syncCalls.Load() != 1 || cleanupCalls.Load() != 1 {
		t.Fatalf("Lifecycle.Close() calls = sync:%d cleanup:%d, want 1/1", syncCalls.Load(), cleanupCalls.Load())
	}
}
