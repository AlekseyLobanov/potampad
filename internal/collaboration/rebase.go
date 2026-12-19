package collaboration

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Section mapping and composition are adapted from @codemirror/state 6.7.6.
// The update fold follows @codemirror/collab 6.1.1. See LICENSE.codemirror.

const (
	unchanged = -1
	finished  = -2
)

type operation struct {
	old, inserted int
	text          string
}

func (op operation) after() int {
	if op.inserted == unchanged {
		return op.old
	}
	return op.inserted
}

type cursor struct {
	operation
	sections []operation
	index    int
	offset   int
}

func start(set []operation) cursor {
	c := cursor{sections: set, index: -1}
	c.next()
	return c
}

func (c *cursor) next() {
	c.index++
	c.offset = 0
	if c.index < len(c.sections) {
		c.operation = c.sections[c.index]
	} else {
		c.operation = operation{inserted: finished}
	}
}

func (c *cursor) done() bool { return c.inserted == finished }

func (c *cursor) forward(n int) {
	if c.old == n {
		c.next()
	} else {
		c.old -= n
		c.offset += n
	}
}

func (c *cursor) forwardOutput(n int) {
	switch c.inserted {
	case unchanged:
		c.forward(n)
	case n:
		c.next()
	default:
		c.inserted -= n
		c.offset += n
	}
}

func addOperation(set *[]operation, op operation, join bool) {
	if op.old == 0 && op.inserted <= 0 {
		return
	}
	sections := *set
	if len(sections) > 0 {
		last := &sections[len(sections)-1]
		switch {
		case op.inserted <= 0 && last.inserted == op.inserted:
			last.old += op.old
			return
		case join || (op.old == 0 && last.old == 0):
			last.old += op.old
			last.inserted += op.inserted
			last.text += op.text
			return
		}
	}
	*set = append(*set, op)
}

func canonicalUpdates(mode Mode, updates []Update, pending [][]operation, since []Update, over [][]operation) ([]Update, error) {
	if mode == RebaseRevisions {
		return rebaseByRevision(updates, pending, since, over)
	}
	skipped, remote, err := foldRemote(updates, pending, since, over)
	if err != nil {
		return nil, err
	}
	result := make([]Update, len(updates)-skipped)
	copy(result, updates[skipped:])
	if remote == nil {
		return result, nil
	}
	for i, local := range pending[skipped:] {
		mapped := mapOperations(local, remote, false, true)
		remote = mapOperations(remote, local, true, false)
		raw, err := encodeOperations(mapped)
		if err != nil {
			return nil, err
		}
		result[i].Changes = raw
	}
	return result, nil
}

func foldRemote(updates []Update, pending [][]operation, since []Update, over [][]operation) (int, []operation, error) {
	var remote []operation
	var skip int
	for i, canonical := range since {
		switch {
		case skip < len(updates) && updates[skip].ClientID == canonical.ClientID:
			sent := pending[skip]
			if remote != nil {
				mapped := mapOperations(sent, remote, false, false)
				if outputLength(mapped) != outputLength(over[i]) {
					return 0, nil, fmt.Errorf("inconsistent acknowledged revision: %w", ErrInvalidRequest)
				}
				remote = mapOperations(remote, sent, true, false)
			} else if outputLength(sent) != outputLength(over[i]) {
				return 0, nil, fmt.Errorf("inconsistent acknowledged revision: %w", ErrInvalidRequest)
			}
			skip++
		case remote != nil:
			remote = composeDescriptions(remote, over[i])
		default:
			remote = over[i]
		}
	}
	return skip, remote, nil
}

func rebaseByRevision(updates []Update, pending [][]operation, since []Update, over [][]operation) ([]Update, error) {
	var skip int
	for i, canonical := range since {
		if skip == len(updates) {
			break
		}
		if canonical.ClientID == updates[skip].ClientID {
			if outputLength(pending[skip]) != outputLength(over[i]) {
				return nil, fmt.Errorf("inconsistent acknowledged revision: %w", ErrInvalidRequest)
			}
			skip++
			continue
		}
		remote := over[i]
		for j := skip; j < len(pending); j++ {
			local := pending[j]
			pending[j] = mapOperations(local, remote, false, true)
			remote = mapOperations(remote, local, true, false)
		}
	}
	result := make([]Update, len(updates)-skip)
	for i, op := range pending[skip:] {
		raw, err := encodeOperations(op)
		if err != nil {
			return nil, err
		}
		result[i] = Update{ClientID: updates[i+skip].ClientID, Changes: raw}
	}
	return result, nil
}

func outputLength(set []operation) int {
	var length int
	for _, op := range set {
		length += op.after()
	}
	return length
}

func encodeOperations(set []operation) (json.RawMessage, error) {
	parts := make([]any, 0, len(set))
	for _, op := range set {
		if op.inserted == unchanged {
			parts = append(parts, op.old)
			continue
		}
		part := []any{op.old}
		if op.inserted > 0 {
			for line := range strings.SplitSeq(op.text, "\n") {
				part = append(part, line)
			}
		}
		parts = append(parts, part)
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		return nil, fmt.Errorf("encode canonical change: %w", err)
	}
	return raw, nil
}

// mapOperations maps A onto the output of B. Both inputs describe the same
// base length. Equal-position edits are ordered by length, then precedence.
func mapOperations(setA, setB []operation, before, keepText bool) []operation {
	a, b := start(setA), start(setB)
	mapped := make([]operation, 0)
	inserted := -1
	for !a.done() || !b.done() {
		switch {
		case a.inserted == unchanged && b.inserted == unchanged:
			n := min(a.old, b.old)
			addOperation(&mapped, operation{old: n, inserted: unchanged}, false)
			a.forward(n)
			b.forward(n)
		case comesBefore(&a, &b, inserted, before):
			inserted = crossRemote(&a, &b, &mapped, inserted, keepText)
		default:
			inserted = crossLocal(&a, &b, &mapped, inserted, keepText)
		}
	}
	return mapped
}

func comesBefore(a, b *cursor, inserted int, before bool) bool {
	return b.inserted >= 0 && (a.inserted < 0 || inserted == a.index ||
		(a.offset == 0 && (b.old < a.old || (b.old == a.old && !before))))
}

func crossRemote(a, b *cursor, mapped *[]operation, inserted int, keepText bool) int {
	addOperation(mapped, operation{old: b.inserted, inserted: unchanged}, false)
	for left := b.old; left > 0; {
		part := min(a.old, left)
		if a.inserted >= 0 && inserted < a.index && a.old <= part {
			op := operation{inserted: a.inserted}
			if keepText {
				op.text = a.text
			}
			addOperation(mapped, op, false)
			inserted = a.index
		}
		a.forward(part)
		left -= part
	}
	b.next()
	return inserted
}

func crossLocal(a, b *cursor, mapped *[]operation, inserted int, keepText bool) int {
	var consumed int
	left := a.old
consume:
	for left > 0 {
		switch {
		case b.inserted == unchanged:
			part := min(left, b.old)
			consumed += part
			left -= part
			b.forward(part)
		case b.inserted == 0 && b.old < left:
			left -= b.old
			b.next()
		default:
			break consume
		}
	}
	op := operation{old: consumed}
	if inserted < a.index {
		op.inserted = a.inserted
		if keepText {
			op.text = a.text
		}
	}
	addOperation(mapped, op, false)
	inserted = a.index
	a.forward(a.old - left)
	return inserted
}

// composeDescriptions combines A then B without carrying inserted text.
func composeDescriptions(setA, setB []operation) []operation {
	a, b := start(setA), start(setB)
	out := make([]operation, 0)
	open := false
	for !a.done() || !b.done() {
		switch {
		case a.inserted == 0:
			addOperation(&out, operation{old: a.old}, open)
			a.next()
		case b.old == 0 && !b.done():
			addOperation(&out, operation{inserted: b.inserted}, open)
			b.next()
		default:
			n := min(a.after(), b.old)
			prevLen := len(out)
			addOperation(&out, composedPiece(&a, &b, n), open)
			open = (a.inserted > n || (b.inserted >= 0 && b.old > n)) && (open || len(out) > prevLen)
			a.forwardOutput(n)
			b.forward(n)
		}
	}
	return out
}

func composedPiece(a, b *cursor, n int) operation {
	old := 0
	if a.inserted == unchanged {
		old = n
	} else if a.offset == 0 {
		old = a.old
	}
	switch {
	case a.inserted == unchanged && b.inserted == unchanged:
		return operation{old: old, inserted: unchanged}
	case b.inserted == unchanged:
		return operation{old: old, inserted: n}
	case b.offset == 0:
		return operation{old: old, inserted: b.inserted}
	default:
		return operation{old: old}
	}
}
