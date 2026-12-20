package logging

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const stderrPath = "stderr"

var errInvalidOutput = errors.New("invalid logging output")

type outputSink struct {
	path  string
	sink  zapcore.WriteSyncer
	close func()
}

// New builds independently filtered log cores. Call cleanup after the last log
// record, including on startup failure. Cleanup is idempotent and syncs files.
func New(cfg config.Logging) (*zap.Logger, func() error, error) {
	if len(cfg.Outputs) == 0 {
		return nil, nil, fmt.Errorf("no log outputs: %w", errInvalidOutput)
	}

	cores := make([]zapcore.Core, 0, len(cfg.Outputs))
	sinks := make([]outputSink, 0, len(cfg.Outputs))
	for _, output := range cfg.Outputs {
		core, sink, err := newCore(output)
		if err != nil {
			return nil, nil, errors.Join(err, closeSinks(sinks))
		}
		cores = append(cores, core)
		sinks = append(sinks, sink)
	}

	cleanup := sync.OnceValue(func() error { return closeSinks(sinks) })
	return zap.New(zapcore.NewTee(cores...)).Named("app").With(buildHashField()), cleanup, nil
}

func newCore(output config.Output) (zapcore.Core, outputSink, error) {
	if strings.TrimSpace(output.Level) == "" {
		return nil, outputSink{}, fmt.Errorf("empty log level: %w", errInvalidOutput)
	}
	level, err := zapcore.ParseLevel(output.Level)
	if err != nil {
		return nil, outputSink{}, fmt.Errorf("parse log level %q: %w", output.Level, err)
	}

	encoderCfg := zap.NewProductionEncoderConfig()
	encoderCfg.EncodeTime = zapcore.ISO8601TimeEncoder
	var encoder zapcore.Encoder
	switch output.Format {
	case "json":
		encoder = zapcore.NewJSONEncoder(encoderCfg)
	case "plain":
		encoder = zapcore.NewConsoleEncoder(encoderCfg)
	default:
		return nil, outputSink{}, fmt.Errorf("unsupported log format %q: %w", output.Format, errInvalidOutput)
	}

	path, err := sinkPath(output.Path)
	if err != nil {
		return nil, outputSink{}, err
	}
	sink, closeSink, err := zap.Open(path)
	if err != nil {
		return nil, outputSink{}, fmt.Errorf("open log output %q: %w", output.Path, err)
	}
	return zapcore.NewCore(encoder, sink, level), outputSink{path: path, sink: sink, close: closeSink}, nil
}

func sinkPath(path string) (string, error) {
	if path == stderrPath {
		return path, nil
	}
	if strings.TrimSpace(path) == "" || path == "stdout" || strings.Contains(path, "://") {
		return "", fmt.Errorf("unsupported log path %q: %w", path, errInvalidOutput)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve log path %q: %w", path, err)
	}
	return absolute, nil
}

func closeSinks(sinks []outputSink) error {
	var result error
	for _, output := range sinks {
		// Sync on a terminal or pipe is unsupported on several platforms.
		// Zap writes unbuffered to stderr, so only sync real log files.
		if output.path != stderrPath {
			if err := output.sink.Sync(); err != nil {
				result = errors.Join(result, fmt.Errorf("sync log output %q: %w", output.path, err))
			}
		}
		output.close()
	}
	return result
}
