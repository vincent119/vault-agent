// Package logger 提供應用程式日誌初始化，依 config 的 log 設定與 env 呼叫 zlogger。
package logger

import (
	"errors"
	"slices"
	"sync"

	"github.com/vincent119/zlogger"

	"vault-agent/internal/configs"
)

type configureFunc func(*zlogger.ConfigPatch) (func() error, error)
type loggerGetter func() *zlogger.Logger

// Lifecycle 持有已初始化的 logger，並確保關閉時先同步再釋放資源。
type Lifecycle struct {
	Logger *zlogger.Logger

	syncLogger func() error
	cleanup    func() error
	closeOnce  sync.Once
	closeErr   error
}

// InitLogger 使用可回報錯誤的 zlogger Configure 初始化全域日誌。
func InitLogger(env string, logCfg *configs.LogConfig) (*Lifecycle, error) {
	return initLoggerWith(env, logCfg, zlogger.Configure, zlogger.GetLogger)
}

func initLoggerWith(
	env string,
	logCfg *configs.LogConfig,
	configure configureFunc,
	getLogger loggerGetter,
) (*Lifecycle, error) {
	cleanup, err := configure(toZloggerConfigPatch(env, logCfg))
	if err != nil {
		return nil, err
	}
	if cleanup == nil {
		return nil, errors.New("logger cleanup is nil")
	}

	configuredLogger := getLogger()
	if configuredLogger == nil {
		return nil, errors.Join(errors.New("configured logger is nil"), cleanup())
	}
	return &Lifecycle{
		Logger:     configuredLogger,
		syncLogger: configuredLogger.Sync,
		cleanup:    cleanup,
	}, nil
}

// Close 可安全重複或並行呼叫，且即使同步失敗也會執行 cleanup。
func (l *Lifecycle) Close() error {
	if l == nil {
		return nil
	}
	l.closeOnce.Do(func() {
		var syncErr error
		if l.syncLogger != nil {
			syncErr = l.syncLogger()
		}
		var cleanupErr error
		if l.cleanup != nil {
			cleanupErr = l.cleanup()
		}
		l.closeErr = errors.Join(syncErr, cleanupErr)
	})
	return l.closeErr
}

// toZloggerConfigPatch 保留 vault-agent 既有預設與 prod 覆寫，再交由 zlogger 正規化及驗證。
func toZloggerConfigPatch(env string, config *configs.LogConfig) *zlogger.ConfigPatch {
	level := "info"
	format := "console"
	outputs := []string{"console"}
	addCaller := true
	addStacktrace := false
	development := true
	colorEnabled := true
	logPath := ""
	fileName := ""

	if config != nil {
		if config.Level != "" {
			level = config.Level
		}
		if config.Format != "" {
			format = config.Format
		}
		if len(config.Outputs) > 0 {
			outputs = slices.Clone(config.Outputs)
		}
		logPath = config.LogPath
		fileName = config.FileName
		addCaller = config.AddCaller
		addStacktrace = config.AddStacktrace
		development = config.Development
		colorEnabled = config.ColorEnabled
	}
	if env == "prod" {
		format = "json"
		development = false
		colorEnabled = false
	}

	patch := &zlogger.ConfigPatch{
		Level:         &level,
		Format:        &format,
		Outputs:       &outputs,
		AddCaller:     &addCaller,
		AddStacktrace: &addStacktrace,
		Development:   &development,
		ColorEnabled:  &colorEnabled,
	}
	if logPath != "" {
		patch.LogPath = &logPath
	}
	if fileName != "" {
		patch.FileName = &fileName
	}
	return patch
}
