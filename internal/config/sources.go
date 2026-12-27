package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

func envKey(key string) string {
	return "POTAMPAD_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

func loadFields(v *viper.Viper, defaults map[string]any) (map[string]string, error) {
	for _, key := range v.AllKeys() {
		if _, known := defaults[key]; !known && !secretField(key) {
			return nil, fmt.Errorf("unknown TOML field: %w", errInvalidConfig)
		}
	}
	sources := make(map[string]string, len(defaults))
	for key, fallback := range defaults {
		value, source, err := resolveField(v, key, fallback)
		if err != nil {
			return nil, fmt.Errorf("invalid %s field %s: %w", source, key, errInvalidConfig)
		}
		v.Set(key, value)
		sources[key] = source
	}
	return sources, nil
}

func resolveField(v *viper.Viper, key string, fallback any) (any, string, error) {
	if v.InConfig(key) {
		value, err := decodeTOML(v.Get(key), fallback)
		return value, sourceTOML, err
	}
	if raw, present := os.LookupEnv(envKey(key)); present {
		value, err := decodeEnv(raw, fallback)
		return value, sourceEnv, err
	}
	return fallback, sourceDefault, nil
}

func decodeTOML(raw, fallback any) (any, error) {
	switch fallback.(type) {
	case time.Duration:
		if text, ok := raw.(string); ok {
			return parseDuration(text)
		}
	case bool:
		if _, ok := raw.(bool); ok {
			return raw, nil
		}
	case string:
		if _, ok := raw.(string); ok {
			return raw, nil
		}
	case int:
		if value, ok := raw.(int64); ok {
			return parseInt(strconv.FormatInt(value, 10))
		}
	case float64:
		switch raw.(type) {
		case float64, int64:
			return raw, nil
		}
	case []string:
		var list []string
		if err := decodeTOMLArray(raw, &list); err == nil {
			return list, nil
		}
	case []Output:
		var outputs []Output
		if err := decodeTOMLArray(raw, &outputs); err == nil {
			return outputs, nil
		}
	}
	return nil, errInvalidConfig
}

func decodeTOMLArray(raw, target any) error {
	if _, ok := raw.([]any); !ok {
		return errInvalidConfig
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("encode TOML array: %w", err)
	}
	return decodeArray(string(data), target)
}

func decodeArray(raw string, target any) error {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") || !json.Valid([]byte(trimmed)) {
		return errInvalidConfig
	}
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode array: %w", err)
	}
	return nil
}

func decodeEnv(raw string, fallback any) (any, error) {
	switch fallback.(type) {
	case string:
		return raw, nil
	case bool:
		if value, err := strconv.ParseBool(raw); err == nil {
			return value, nil
		}
	case int:
		return parseInt(raw)
	case float64:
		if value, err := strconv.ParseFloat(raw, 64); err == nil {
			return value, nil
		}
	case time.Duration:
		return parseDuration(raw)
	case []string:
		return strings.Split(raw, ","), nil
	case []Output:
		var outputs []Output
		if err := decodeArray(raw, &outputs); err == nil {
			return outputs, nil
		}
	}
	return nil, errInvalidConfig
}

func parseInt(raw string) (int, error) {
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errInvalidConfig
	}
	return value, nil
}

func parseDuration(raw string) (time.Duration, error) {
	duration, err := time.ParseDuration(raw)
	if err != nil || duration%time.Millisecond != 0 {
		return 0, errInvalidConfig
	}
	return duration, nil
}

func secretField(key string) bool {
	switch key {
	case "database.dsn", "database.dsn_file", "admin.token", "admin.token_file", "protection.pow.secret", "protection.pow.secret_file":
		return true
	default:
		return false
	}
}

func resolveSecret(v *viper.Viper, key string) (string, error) {
	fileKey := key + "_file"
	direct, hasDirect := os.LookupEnv(envKey(key))
	file, hasFile := os.LookupEnv(envKey(fileKey))
	tomlDirect, tomlFile := v.InConfig(key), v.InConfig(fileKey)
	if (hasDirect && hasFile) || (tomlDirect && tomlFile) {
		return "", fmt.Errorf("both %s and %s set in one source: %w", key, fileKey, errInvalidConfig)
	}
	if tomlDirect {
		value, ok := v.Get(key).(string)
		if !ok {
			return "", fmt.Errorf("invalid secret field %s: %w", key, errInvalidConfig)
		}
		v.Set(key, "")
		return value, nil
	}
	if tomlFile {
		value, ok := v.Get(fileKey).(string)
		if !ok {
			return "", fmt.Errorf("invalid secret file field %s: %w", fileKey, errInvalidConfig)
		}
		v.Set(fileKey, "")
		return readSecretFile(value)
	}
	if hasFile {
		return readSecretFile(file)
	}
	return direct, nil
}

func readSecretFile(file string) (string, error) {
	if file == "" {
		return "", fmt.Errorf("secret file path is empty: %w", errInvalidConfig)
	}
	contents, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read secret file: %w", err)
	}
	return strings.TrimRight(string(contents), "\r\n"), nil
}

func metricsSources(sources map[string]string) map[string]string {
	result := make(map[string]string)
	for key, source := range sources {
		if strings.HasPrefix(key, "metrics.") {
			result[key] = source
		}
	}
	return result
}
