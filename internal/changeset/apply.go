package changeset

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Result struct {
	Text           string
	Added, Deleted int
	Portable       []PortableChange
}

func Apply(text string, raw json.RawMessage) (Result, error) {
	sections, err := Decode(raw)
	if err != nil {
		return Result{}, err
	}
	return applySections(text, sections)
}

func applySections(text string, sections []Section) (Result, error) {
	var output strings.Builder
	result := Result{Portable: make([]PortableChange, 0)}
	var offset, position int
	editFrom := -1
	insertFrom := 0
	flushEdit := func() {
		if editFrom >= 0 {
			result.Portable = append(result.Portable, PortableChange{From: editFrom, To: position, Insert: output.String()[insertFrom:]})
			editFrom = -1
		}
	}
	for i, section := range sections {
		read, runes, err := consumeUTF16(text[offset:], section.Length)
		if err != nil {
			return Result{}, fmt.Errorf("section %d: %w", i, err)
		}
		if section.Changed {
			if editFrom < 0 {
				editFrom, insertFrom = position, output.Len()
			}
			output.WriteString(section.Insert)
			result.Added += utf8.RuneCountInString(section.Insert)
			result.Deleted += runes
		} else {
			flushEdit()
			output.WriteString(text[offset : offset+read])
		}
		position += section.Length
		offset += read
	}
	if offset != len(text) {
		return Result{}, fmt.Errorf("unconsumed source text: %w", ErrInvalidChangeSet)
	}
	flushEdit()
	result.Text = output.String()
	return result, nil
}

func consumeUTF16(text string, units int) (consumed, runes int, err error) {
	for units > 0 {
		if consumed == len(text) {
			return 0, 0, fmt.Errorf("range exceeds source length: %w", ErrInvalidChangeSet)
		}
		r, size := utf8.DecodeRuneInString(text[consumed:])
		if (r == utf8.RuneError && size == 1) || r == 0 || r == '\r' {
			return 0, 0, fmt.Errorf("noncanonical source text: %w", ErrInvalidChangeSet)
		}
		units -= utf16.RuneLen(r)
		consumed += size
		runes++
	}
	if units < 0 {
		return 0, 0, fmt.Errorf("range splits a surrogate pair: %w", ErrInvalidChangeSet)
	}
	return consumed, runes, nil
}
