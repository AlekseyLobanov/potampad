package changeset

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

type metricsBenchmarkCase struct {
	name, text string
	changes    []json.RawMessage
}

func metricsBenchmarkCases() []metricsBenchmarkCase {
	const size = 240 * 1024
	ascii := strings.Repeat("a", size)
	emoji := strings.Repeat("a😀é\n", size/8)
	cases := []metricsBenchmarkCase{
		{name: "tail", text: ascii},
		{name: "alternating-ends", text: ascii},
		{name: "front-grow-shrink", text: ascii},
		{name: "multiple-sections", text: ascii},
		{name: "emoji", text: emoji},
	}
	const revisions = 2000
	for i := range revisions {
		cases[0].changes = append(cases[0].changes, fmt.Appendf(nil, `[%d,[1,"b"]]`, size-1))
		position := (i % 2) * (size - 1)
		cases[1].changes = append(cases[1].changes, fmt.Appendf(nil, `[%d,[1,"b"],%d]`, position, size-position-1))
		if i%2 == 0 {
			cases[2].changes = append(cases[2].changes, fmt.Appendf(nil, `[[0,"x"],%d]`, size))
		} else {
			cases[2].changes = append(cases[2].changes, fmt.Appendf(nil, `[[1],%d]`, size))
		}
		cases[3].changes = append(cases[3].changes, fmt.Appendf(nil, `[[1,"b"],%d,[1,"c"]]`, size-2))
		cases[4].changes = append(cases[4].changes, fmt.Appendf(nil, `[%d,[2,"🌊"],2]`, (size/8)*5-4))
	}
	return cases
}

// Every operation includes initialization and the whole 2,000-revision replay.
// All three approaches decode the same ChangeSet JSON with the same validator.
func BenchmarkMetricsReplay(b *testing.B) {
	for _, fixture := range metricsBenchmarkCases() {
		b.Run(fixture.name, func(b *testing.B) {
			for _, approach := range []string{"original", "incremental-count", "widths"} {
				b.Run(approach, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						var chars int
						var err error
						if approach == "widths" {
							chars, err = benchmarkWidthReplay(fixture)
						} else {
							chars, err = benchmarkTextReplay(fixture, approach == "original")
						}
						if err != nil {
							b.Fatal(err)
						}
						if chars != utf8.RuneCountInString(fixture.text) {
							b.Fatalf("wrong final character count: %d", chars)
						}
					}
				})
			}
		})
	}
}

func BenchmarkMetricsFragmented(b *testing.B) {
	const pairs = 131072
	fixture := metricsBenchmarkCase{
		text: strings.Repeat("ab", pairs),
		changes: []json.RawMessage{json.RawMessage("[" +
			strings.TrimSuffix(strings.Repeat("[1],1,", pairs), ",") + "]")},
	}
	for _, approach := range []string{"original", "widths"} {
		b.Run(approach, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var chars int
				var err error
				if approach == "widths" {
					chars, err = benchmarkWidthReplay(fixture)
				} else {
					chars, err = benchmarkTextReplay(fixture, true)
				}
				if err != nil || chars != pairs {
					b.Fatalf("fragmented replay: count %d, error %v", chars, err)
				}
			}
		})
	}
}

func benchmarkWidthReplay(fixture metricsBenchmarkCase) (int, error) {
	m, err := NewMetrics(fixture.text)
	if err != nil {
		return 0, err
	}
	for _, raw := range fixture.changes {
		if _, err := m.Apply(raw); err != nil {
			return 0, err
		}
	}
	return m.CharCount(), nil
}

func benchmarkTextReplay(fixture metricsBenchmarkCase, recount bool) (int, error) {
	text := fixture.text
	chars := utf8.RuneCountInString(text)
	for _, raw := range fixture.changes {
		result, err := Apply(text, raw)
		if err != nil {
			return 0, err
		}
		if recount {
			before := utf8.RuneCountInString(text)
			chars = utf8.RuneCountInString(result.Text)
			if chars != before+result.Added-result.Deleted {
				return 0, ErrInvalidChangeSet
			}
		} else {
			chars += result.Added - result.Deleted
		}
		text = result.Text
	}
	return chars, nil
}
