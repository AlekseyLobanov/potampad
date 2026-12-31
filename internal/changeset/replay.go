package changeset

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Replay keeps one mutable UTF-16 document while deriving portable operations.
// UTF-16 positions address the buffer directly, so small revisions do not need
// to scan or rebuild the full UTF-8 string. One instance belongs to one replay.
type Replay struct {
	units []uint16
}

func NewReplay(text string) (*Replay, error) {
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\r") {
		return nil, fmt.Errorf("noncanonical replay source: %w", ErrInvalidChangeSet)
	}
	r := &Replay{units: make([]uint16, 0, len(text))}
	for _, char := range text {
		r.units = utf16.AppendRune(r.units, char)
	}
	return r, nil
}

// Text materializes a snapshot. Export calls it once to verify the final text,
// rather than allocating a complete document for every accepted revision.
func (r *Replay) Text() string {
	var text strings.Builder
	text.Grow(len(r.units))
	for i := 0; i < len(r.units); i++ {
		char := rune(r.units[i])
		// Construction and Apply preserve valid pairs, so the low unit
		// always follows a high surrogate and is consumed together with it.
		if utf16.IsSurrogate(char) {
			char = utf16.DecodeRune(char, rune(r.units[i+1]))
			i++
		}
		text.WriteRune(char)
	}
	return text.String()
}

// Apply validates the entire source range before modifying state. Returned
// inserts own only inserted text and never refer to the document buffer.
func (r *Replay) Apply(raw json.RawMessage) ([]PortableChange, error) {
	sections, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	if err := r.validate(sections); err != nil {
		return nil, err
	}
	plan := planReplay(sections)
	portable := portableSections(sections, plan.groups)
	r.apply(sections, plan)
	return portable, nil
}

// ApplyWithLineGap compares the previous edit's ending position with the
// first changed source position in this revision's input document. The
// returned end is the last changed position in the resulting document.
// A negative previous end or an empty change has no location signal.
func (r *Replay) ApplyWithLineGap(raw json.RawMessage, previousEnd, maxLines int) (end int, distant bool, err error) {
	sections, err := Decode(raw)
	if err != nil {
		return -1, false, err
	}
	if err := r.validate(sections); err != nil {
		return -1, false, err
	}
	if previousEnd > len(r.units) {
		return -1, false, fmt.Errorf("previous edit position exceeds document: %w", ErrInvalidChangeSet)
	}
	first, end := changedPositions(sections)
	if first >= 0 && previousEnd >= 0 {
		distant = r.lineGapExceeds(previousEnd, first, maxLines)
	}
	r.apply(sections, planReplay(sections))
	return end, distant, nil
}

func changedPositions(sections []Section) (first, end int) {
	first, end = -1, -1
	before, after := 0, 0
	for _, section := range sections {
		if section.Changed {
			if first < 0 {
				first = before
			}
			after += insertedUnits(section.Insert)
			end = after
		} else {
			after += section.Length
		}
		before += section.Length
	}
	return first, end
}

func (r *Replay) lineGapExceeds(from, to, maxLines int) bool {
	for _, unit := range r.units[min(from, to):max(from, to)] {
		if unit == '\n' {
			maxLines--
			if maxLines < 0 {
				return true
			}
		}
	}
	return false
}

func (r *Replay) apply(sections []Section, plan replayPlan) {
	if plan.shifts > 1 {
		r.applyLinear(sections, plan.maxGrowth)
	} else {
		r.applyLocal(sections)
	}
}

func (r *Replay) validate(sections []Section) error {
	const firstLow, lastLow = 0xDC00, 0xDFFF
	position := 0
	for _, section := range sections {
		if section.Length > len(r.units)-position {
			return fmt.Errorf("replay source range exceeds document: %w", ErrInvalidChangeSet)
		}
		position += section.Length
		if position < len(r.units) && r.units[position] >= firstLow && r.units[position] <= lastLow {
			return fmt.Errorf("replay range splits a surrogate pair: %w", ErrInvalidChangeSet)
		}
	}
	if position != len(r.units) {
		return fmt.Errorf("unconsumed replay source: %w", ErrInvalidChangeSet)
	}
	return nil
}

type replayPlan struct{ groups, shifts, maxGrowth int }

func planReplay(sections []Section) replayPlan {
	var plan replayPlan
	growth, previousChanged := 0, false
	for _, section := range sections {
		if section.Changed {
			if !previousChanged {
				plan.groups++
			}
			inserted := insertedUnits(section.Insert)
			if inserted != section.Length {
				plan.shifts++
			}
			growth += inserted - section.Length
			plan.maxGrowth = max(plan.maxGrowth, growth)
		}
		previousChanged = section.Changed
	}
	return plan
}

func insertedUnits(text string) int {
	units := 0
	for _, char := range text {
		units += utf16.RuneLen(char)
	}
	return units
}

// Positions count consumed source units; adjacent changed sections form one
// portable replacement. Only their inserted text is copied into the result.
func portableSections(sections []Section, groups int) []PortableChange {
	result := make([]PortableChange, 0, groups)
	position, from := 0, -1
	var insert strings.Builder
	flush := func() {
		if from >= 0 {
			result = append(result, PortableChange{From: from, To: position, Insert: insert.String()})
			from = -1
			insert.Reset()
		}
	}
	for _, section := range sections {
		if section.Changed {
			if from < 0 {
				from = position
			}
			insert.WriteString(section.Insert)
		} else {
			flush()
		}
		position += section.Length
	}
	flush()
	return result
}

func (r *Replay) applyLocal(sections []Section) {
	position := 0
	for _, section := range sections {
		if !section.Changed {
			position += section.Length
			continue
		}
		inserted := insertedUnits(section.Insert)
		oldLength := len(r.units)
		newLength := oldLength - section.Length + inserted
		if newLength > oldLength {
			r.units = slices.Grow(r.units, newLength-oldLength)[:newLength]
		}
		if inserted != section.Length {
			copy(r.units[position+inserted:], r.units[position+section.Length:oldLength])
		}
		r.units = r.units[:newLength]
		position = r.writeInsert(position, section.Insert)
	}
}

// Reserve the largest prefix growth before moving any source. This keeps write
// <= read throughout the forward pass and avoids repeated suffix shifts for
// fragmented changes. Single-splice typing uses the local path instead.
func (r *Replay) applyLinear(sections []Section, maxGrowth int) {
	length := len(r.units)
	if maxGrowth > 0 {
		r.units = slices.Grow(r.units, maxGrowth)[:length+maxGrowth]
		copy(r.units[maxGrowth:], r.units[:length])
	}
	read, write := maxGrowth, 0
	for _, section := range sections {
		if section.Changed {
			write = r.writeInsert(write, section.Insert)
		} else {
			if read != write {
				copy(r.units[write:], r.units[read:read+section.Length])
			}
			write += section.Length
		}
		read += section.Length
	}
	r.units = r.units[:write]
}

func (r *Replay) writeInsert(position int, text string) int {
	inserted := r.units[position:position:len(r.units)]
	for _, char := range text {
		inserted = utf16.AppendRune(inserted, char)
	}
	return position + len(inserted)
}
