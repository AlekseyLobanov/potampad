package changeset

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func TestMetricsCMVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/cm.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name, Before, After string
		Changes             json.RawMessage
		Added, Deleted      int
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			m, err := NewMetrics(v.Before)
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Apply(v.Changes)
			want := Counts{Before: utf8.RuneCountInString(v.Before), After: utf8.RuneCountInString(v.After), Added: v.Added, Deleted: v.Deleted}
			if err != nil || got != want {
				t.Fatalf("got %+v (%v), want %+v", got, err, want)
			}
			assertMetricsState(t, m, v.After)
		})
	}
}

func TestMetricsInvalidChangesAreAtomic(t *testing.T) {
	for _, raw := range []string{
		`[1]`, `[5]`, `[2,2]`, `[1,[1],2]`, `[-1]`, `null`, `[]`,
		`[[0,"x"],2,2]`, `[[0,"\ud800"],4]`, `[1,[999999999999999999999]]`,
	} {
		t.Run(raw, func(t *testing.T) {
			m, err := NewMetrics("a😀b")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Apply(json.RawMessage(raw)); err == nil {
				t.Fatal("invalid change accepted")
			}
			assertMetricsState(t, m, "a😀b")
		})
	}
	for _, text := range []string{"\xff", "\r", "\x00"} {
		if _, err := NewMetrics(text); err == nil {
			t.Fatal("noncanonical source accepted")
		}
	}
}

// Compare a long sequence against the established text replay, including edits
// that move/grow/shrink the width vector and changes with several sections.
func TestMetricsRandomSequence(t *testing.T) {
	random := rand.New(rand.NewPCG(123, 456))
	text := "a😀é\nб𐐷z"
	m, err := NewMetrics(text)
	if err != nil {
		t.Fatal(err)
	}
	const steps = 2000
	for i := range steps {
		runes := []rune(text)
		from := random.IntN(len(runes) + 1)
		to := from + random.IntN(len(runes)-from+1)
		insert := []string{"", "abc", "😀", "éб𐐷", "\n"}[random.IntN(5)]
		prefix := len(utf16.Encode(runes[:from]))
		removed := len(utf16.Encode(runes[from:to]))
		suffix := len(utf16.Encode(runes[to:]))
		encoded, err := json.Marshal([]any{prefix, []any{removed, insert}, suffix})
		if err != nil {
			t.Fatal(err)
		}
		// A newline is encoded as separate CodeMirror lines.
		if insert == "\n" {
			encoded = fmt.Appendf(nil, `[%d,[%d,"",""],%d]`, prefix, removed, suffix)
		}
		text = compareMetricsApply(t, m, text, encoded)
		if i%2 == 0 {
			units := len(utf16.Encode([]rune(text)))
			text = compareMetricsApply(t, m, text, fmt.Appendf(nil, `[[0,"😀"],%d,[0,"z"]]`, units))
		}
	}
}

func TestMetricsResizingSections(t *testing.T) {
	for _, raw := range []string{
		`[[1,"😀x"],[2],1,[2,"y"],1]`,
		`[[1],2,[1,"😀😀"],[2,"𐐷x"],1]`,
	} {
		t.Run(raw, func(t *testing.T) {
			text := "a😀b𐐷c"
			m, err := NewMetrics(text)
			if err != nil {
				t.Fatal(err)
			}
			text = compareMetricsApply(t, m, text, json.RawMessage(raw))
			remaining := len(utf16.Encode([]rune(text))) - surrogatePairUnits
			compareMetricsApply(t, m, text, fmt.Appendf(nil, `[[2],%d]`, remaining))
		})
	}
}

func TestMetricsFragmentedDeletion(t *testing.T) {
	const pairs = 4096
	text := strings.Repeat("ab", pairs)
	raw := json.RawMessage("[" + strings.TrimSuffix(strings.Repeat("[1],1,", pairs), ",") + "]")
	m, err := NewMetrics(text)
	if err != nil {
		t.Fatal(err)
	}
	if after := compareMetricsApply(t, m, text, raw); after != strings.Repeat("b", pairs) {
		t.Fatal("fragmented deletion retained the wrong characters")
	}
}

func compareMetricsApply(t *testing.T, m *Metrics, text string, raw json.RawMessage) string {
	t.Helper()
	result, err := Apply(text, raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Apply(raw)
	want := Counts{Before: utf8.RuneCountInString(text), After: utf8.RuneCountInString(result.Text), Added: result.Added, Deleted: result.Deleted}
	if err != nil || got != want {
		t.Fatalf("%q + %s: got %+v (%v), want %+v", text, raw, got, err, want)
	}
	assertMetricsState(t, m, result.Text)
	return result.Text
}

func assertMetricsState(t *testing.T, m *Metrics, text string) {
	t.Helper()
	want, err := NewMetrics(text)
	if err != nil {
		t.Fatal(err)
	}
	if m.CharCount() != want.CharCount() || !reflect.DeepEqual(m.units, want.units) {
		t.Fatalf("metrics state differs from replay of %q", text)
	}
}

func FuzzMetrics(f *testing.F) {
	f.Add("a😀b", []byte(`[1,[2,"а"],1]`))
	f.Add("", []byte(`[[0,"😀"]]`))
	f.Add("😀", []byte(`[1,1]`))
	f.Fuzz(func(t *testing.T, before string, raw []byte) {
		m, initErr := NewMetrics(before)
		if initErr != nil {
			return
		}
		result, err := Apply(before, raw)
		got, gotErr := m.Apply(raw)
		if (err == nil) != (gotErr == nil) {
			t.Fatalf("validation mismatch: Apply=%v Metrics=%v", err, gotErr)
		}
		if err != nil {
			assertMetricsState(t, m, before)
			return
		}
		want := Counts{Before: utf8.RuneCountInString(before), After: utf8.RuneCountInString(result.Text), Added: result.Added, Deleted: result.Deleted}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		assertMetricsState(t, m, result.Text)
	})
}
