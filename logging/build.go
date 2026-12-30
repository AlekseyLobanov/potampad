package logging

import (
	"os"

	"github.com/AlekseyLobanov/potampad/internal/buildinfo"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func buildHashField() zap.Field {
	info := buildinfo.Current()
	return zap.String("build_hash", buildinfo.Short(info.Backend, info.BackendDirty))
}

func buildFields() []zap.Field {
	info := buildinfo.Current()
	fields := []zap.Field{buildHashField(), zap.String("frontend_build_hash", buildinfo.Short(info.Frontend, info.FrontendDirty))}
	if info.Version != nil {
		fields = append(fields, zap.String("version", *info.Version))
	}
	return fields
}

// ReportCommandError reports an error even if the configured logger could not start.
func ReportCommandError(err error) {
	encoderConfig := zap.NewProductionEncoderConfig()
	encoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder
	logger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(encoderConfig), os.Stderr, zap.ErrorLevel)).Named("app.cli")
	logger.With(buildFields()...).Error("command failed", zap.Error(err))
}
