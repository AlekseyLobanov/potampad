package collaboration

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
)

// MaxRebaseRevisions bounds the authoritative suffix scanned by the spike.
const MaxRebaseRevisions = 512

// Bound coordinate arithmetic independently of the size of the JSON record.
const maxDocumentUnits = 8 << 20

var (
	ErrStaleRevision  = errors.New("stale revision")
	ErrInvalidRequest = errors.New("invalid update request")
)

type Head struct {
	Text     string
	Revision int64
}

type Mode uint8

const (
	RebaseBatch Mode = iota
	RebaseRevisions
	Strict
)

type Push struct {
	BaseRevision int64
	Updates      []Update
	Mode         Mode
}

type Update struct {
	ClientID string          `json:"client_id"`
	Changes  json.RawMessage `json:"changes"`
}

type Accepted struct {
	Text         string
	LastRevision int64
	Updates      []Update
}

// Accept calculates updates against a supplied head. Since contains the
// complete canonical suffix after the request base, ordered by revision.
func Accept(head Head, req Push, since []Update) (Accepted, error) {
	delta := head.Revision - req.BaseRevision
	if req.BaseRevision < 0 || head.Revision < 0 || len(req.Updates) == 0 || req.Mode > Strict {
		return Accepted{}, ErrInvalidRequest
	}
	if delta < 0 || delta > MaxRebaseRevisions || delta != int64(len(since)) || (req.Mode == Strict && delta != 0) {
		return Accepted{}, ErrStaleRevision
	}
	if int64(len(req.Updates)) > math.MaxInt64-head.Revision ||
		!utf8.ValidString(head.Text) || strings.ContainsAny(head.Text, "\x00\r") {
		return Accepted{}, ErrInvalidRequest
	}
	base, over, err := decodeSuffix(since, textUnits(head.Text))
	if err != nil {
		return Accepted{}, err
	}
	pending, err := decodePending(req.Updates, base)
	if err != nil {
		return Accepted{}, err
	}
	canonical, err := canonicalUpdates(req.Mode, req.Updates, pending, since, over)
	if err != nil {
		return Accepted{}, err
	}
	result := Accepted{Text: head.Text, LastRevision: head.Revision, Updates: canonical}
	for _, update := range canonical {
		applied, err := changeset.Apply(result.Text, update.Changes)
		if err != nil {
			return Accepted{}, fmt.Errorf("apply canonical edit: %w: %w", ErrInvalidRequest, err)
		}
		result.Text = applied.Text
		result.LastRevision++
	}
	return result, nil
}

func decodeSuffix(updates []Update, headLength int) (int, [][]operation, error) {
	suffix := make([][]operation, len(updates))
	for i := len(updates) - 1; i >= 0; i-- {
		set, oldLen, newLen, err := decodeUpdate(updates[i])
		if err != nil {
			return 0, nil, fmt.Errorf("canonical update %d: %w", i, err)
		}
		if newLen != headLength {
			return 0, nil, fmt.Errorf("canonical update %d length: %w", i, ErrInvalidRequest)
		}
		suffix[i] = set
		headLength = oldLen
	}
	return headLength, suffix, nil
}

func decodePending(updates []Update, baseLength int) ([][]operation, error) {
	pending := make([][]operation, len(updates))
	for i, update := range updates {
		set, oldLen, newLen, err := decodeUpdate(update)
		if err != nil {
			return nil, fmt.Errorf("pending update %d: %w", i, err)
		}
		if oldLen != baseLength || update.ClientID != updates[0].ClientID {
			return nil, fmt.Errorf("pending update %d length or client: %w", i, ErrInvalidRequest)
		}
		pending[i] = set
		baseLength = newLen
	}
	return pending, nil
}

func decodeUpdate(update Update) ([]operation, int, int, error) {
	if update.ClientID == "" {
		return nil, 0, 0, fmt.Errorf("missing client ID: %w", ErrInvalidRequest)
	}
	sections, err := changeset.Decode(update.Changes)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	set := make([]operation, 0, len(sections))
	var oldLen, newLen int
	for _, section := range sections {
		entry := operation{old: section.Length, inserted: unchanged}
		if section.Changed {
			entry.inserted = textUnits(section.Insert)
			entry.text = section.Insert
		}
		if entry.old > maxDocumentUnits-oldLen || entry.after() > maxDocumentUnits-newLen {
			return nil, 0, 0, fmt.Errorf("update length overflow: %w", ErrInvalidRequest)
		}
		oldLen += entry.old
		newLen += entry.after()
		set = append(set, entry)
	}
	return set, oldLen, newLen, nil
}

func textUnits(text string) int {
	var units int
	for _, r := range text {
		units += utf16.RuneLen(r)
	}
	return units
}
