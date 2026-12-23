package access

import (
	"errors"
	"strings"
)

var ErrAPIRequired = errors.New("valid API token required")

const APIPrefix = "api_"

func APIToken() string { return APIPrefix + SessionToken() }

func ValidAPIToken(raw string) bool {
	if len(raw) != len(APIPrefix)+26 || !strings.HasPrefix(raw, APIPrefix) {
		return false
	}
	for _, c := range raw[len(APIPrefix):] {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", c) {
			return false
		}
	}
	return true
}
