package changeset

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Metrics replays character counts without retaining or rebuilding document
// text. Each UTF-16 unit is represented by one byte: 1 for a code point's
// first unit and 0 for its trailing surrogate. Unchanged sections can then be
// skipped, while deletions and surrogate boundaries remain exact.
// A Metrics instance belongs to one replay; it is not safe for concurrent use.
type Metrics struct {
	units []byte
	chars int
}

// Counts uses Unicode code points, not UTF-16 units or bytes.
type Counts struct {
	Before, After  int
	Added, Deleted int
}

const surrogatePairUnits = 2

func NewMetrics(text string) (*Metrics, error) {
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\r") {
		return nil, fmt.Errorf("noncanonical metrics source: %w", ErrInvalidChangeSet)
	}
	m := &Metrics{chars: utf8.RuneCountInString(text)}
	m.units = make([]byte, 0, len(text))
	for _, r := range text {
		m.units = append(m.units, 1)
		if utf16.RuneLen(r) == surrogatePairUnits {
			m.units = append(m.units, 0)
		}
	}
	return m, nil
}

func (m *Metrics) CharCount() int { return m.chars }

// Apply validates all source boundaries before changing state. Failed changes
// leave the counters intact. It intentionally does not generate portable edits.
func (m *Metrics) Apply(raw json.RawMessage) (Counts, error) {
	sections, err := Decode(raw)
	if err != nil {
		return Counts{}, err
	}
	if err := m.validate(sections); err != nil {
		return Counts{}, err
	}
	counts, maxGrowth, shifts := m.plan(sections)
	if shifts > 1 {
		m.applyLinear(sections, maxGrowth)
	} else {
		m.applyLocal(sections)
	}
	m.chars = counts.After
	return counts, nil
}

func (m *Metrics) plan(sections []Section) (Counts, int, int) {
	counts := Counts{Before: m.chars}
	position, growth, maxGrowth, shifts := 0, 0, 0, 0
	for _, section := range sections {
		if section.Changed {
			for _, unit := range m.units[position : position+section.Length] {
				counts.Deleted += int(unit)
			}
			insertUnits := 0
			for _, r := range section.Insert {
				insertUnits += utf16.RuneLen(r)
				counts.Added++
			}
			if insertUnits != section.Length {
				shifts++
			}
			growth += insertUnits - section.Length
			maxGrowth = max(maxGrowth, growth)
		}
		position += section.Length
	}
	counts.After = counts.Before + counts.Added - counts.Deleted
	return counts, maxGrowth, shifts
}

func (m *Metrics) applyLocal(sections []Section) {
	position := 0
	for _, section := range sections {
		if !section.Changed {
			position += section.Length
			continue
		}
		insertUnits := 0
		for _, r := range section.Insert {
			insertUnits += utf16.RuneLen(r)
		}
		m.replace(position, section.Length, insertUnits, section.Insert)
		position += insertUnits
	}
}

// Repeated suffix shifts can become quadratic for fragmented changes. Reserve
// the largest prefix growth once so a forward pass cannot overwrite unread
// units, then copy each retained span once. A single splice uses the local path
// to keep ordinary typing at the end independent of document length.
func (m *Metrics) applyLinear(sections []Section, maxGrowth int) {
	length := len(m.units)
	if maxGrowth > 0 {
		m.units = slices.Grow(m.units, maxGrowth)[:length+maxGrowth]
		copy(m.units[maxGrowth:], m.units[:length])
	}
	read, write := maxGrowth, 0
	for _, section := range sections {
		if !section.Changed {
			if read != write {
				copy(m.units[write:], m.units[read:read+section.Length])
			}
			write += section.Length
		} else {
			write = m.writeInsert(write, section.Insert)
		}
		read += section.Length
	}
	m.units = m.units[:write]
}

func (m *Metrics) validate(sections []Section) error {
	position := 0
	for _, section := range sections {
		if section.Length > len(m.units)-position {
			return fmt.Errorf("metrics source range exceeds document: %w", ErrInvalidChangeSet)
		}
		position += section.Length
		if position < len(m.units) && m.units[position] == 0 {
			return fmt.Errorf("metrics range splits a surrogate pair: %w", ErrInvalidChangeSet)
		}
	}
	if position != len(m.units) {
		return fmt.Errorf("unconsumed metrics source: %w", ErrInvalidChangeSet)
	}
	return nil
}

func (m *Metrics) replace(position, removed, inserted int, text string) {
	oldLength := len(m.units)
	newLength := oldLength - removed + inserted
	if newLength > oldLength {
		m.units = slices.Grow(m.units, newLength-oldLength)[:newLength]
	}
	if inserted != removed {
		copy(m.units[position+inserted:], m.units[position+removed:oldLength])
	}
	m.units = m.units[:newLength]
	m.writeInsert(position, text)
}

func (m *Metrics) writeInsert(position int, text string) int {
	for _, r := range text {
		m.units[position] = 1
		position++
		if utf16.RuneLen(r) == surrogatePairUnits {
			m.units[position] = 0
			position++
		}
	}
	return position
}
