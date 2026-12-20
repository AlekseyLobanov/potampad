package logging

import (
	"os"
	"runtime/debug"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func buildHashField() zap.Field {
	hash := buildHash
	if hash == "" {
		info, _ := debug.ReadBuildInfo()
		hash = revisionFromBuildInfo(info)
	}
	return zap.String("build_hash", hash)
}

func revisionFromBuildInfo(info *debug.BuildInfo) string {
	const shortLength = 8
	var revision string
	dirty := false
	if info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				dirty = setting.Value == "true"
			}
		}
	}
	if len(revision) < shortLength {
		return "unknown"
	}
	revision = revision[:shortLength]
	if dirty {
		revision += "-dirty"
	}
	return revision
}

// ReportCommandError reports an error even if the configured logger could not start.
func ReportCommandError(err error) {
	encoderConfig := zap.NewProductionEncoderConfig()
	encoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder
	logger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(encoderConfig), os.Stderr, zap.ErrorLevel)).Named("app.cli")
	logger.Error("command failed", buildHashField(), zap.Error(err))
}
