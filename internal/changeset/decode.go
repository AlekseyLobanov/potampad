package changeset

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrInvalidChangeSet = errors.New("invalid CodeMirror changeset")

// Section consumes Length UTF-16 units from the source. When Changed is true,
// Insert replaces those units. An unchanged section copies the source.
type Section struct {
	Length  int
	Insert  string
	Changed bool
}

func Decode(raw json.RawMessage) ([]Section, error) {
	raw = bytes.TrimSpace(raw)
	var encoded []json.RawMessage
	if !utf8.Valid(raw) || len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &encoded) != nil {
		return nil, fmt.Errorf("expected a JSON array: %w", ErrInvalidChangeSet)
	}
	sections := make([]Section, 0, len(encoded))
	for i, part := range encoded {
		section, err := decodeSection(part)
		if err != nil {
			return nil, fmt.Errorf("section %d: %w", i, err)
		}
		if section.Length != 0 || section.Insert != "" {
			sections = append(sections, section)
		}
	}
	return sections, nil
}

func decodeSection(raw json.RawMessage) (Section, error) {
	if raw[0] != '[' {
		length, err := decodeLength(raw)
		return Section{Length: length}, err
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return Section{}, fmt.Errorf("expected replacement length: %w", ErrInvalidChangeSet)
	}
	length, err := decodeLength(parts[0])
	if err != nil {
		return Section{}, err
	}
	var insert strings.Builder
	for i, raw := range parts[1:] {
		line, err := decodeLine(raw)
		if err != nil {
			return Section{}, err
		}
		if i > 0 {
			insert.WriteByte('\n')
		}
		insert.WriteString(line)
	}
	return Section{Length: length, Insert: insert.String(), Changed: true}, nil
}

func decodeLength(raw json.RawMessage) (int, error) {
	length, err := strconv.Atoi(string(raw))
	if err != nil || length < 0 {
		return 0, fmt.Errorf("expected nonnegative integer length: %w", ErrInvalidChangeSet)
	}
	return length, nil
}

func decodeLine(raw json.RawMessage) (string, error) {
	var line string
	if raw[0] != '"' || json.Unmarshal(raw, &line) != nil {
		return "", fmt.Errorf("expected text line: %w", ErrInvalidChangeSet)
	}
	// encoding/json substitutes U+FFFD for lone surrogates. Check the original
	// escapes so that an intentionally written U+FFFD remains valid.
	if !pairedSurrogates(raw) || strings.ContainsAny(line, "\x00\r\n") {
		return "", fmt.Errorf("noncanonical text line: %w", ErrInvalidChangeSet)
	}
	return line, nil
}

func pairedSurrogates(raw []byte) bool {
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		// JSON syntax has already been checked, including all hex digits.
		value, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case value >= 0xDC00 && value <= 0xDFFF:
			return false
		case value >= 0xD800 && value <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return false
			}
			i += 6
		}
	}
	return true
}
