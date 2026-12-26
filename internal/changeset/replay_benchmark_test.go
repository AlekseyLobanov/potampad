package changeset

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every operation replays 2,000 revisions and materializes the final document.
// Unlike the storage benchmark, this does not retain every portable revision.
func BenchmarkPortableReplay(b *testing.B) {
	for _, fixture := range metricsBenchmarkCases() {
		want, err := legacyPortableReplay(fixture)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fixture.name, func(b *testing.B) {
			for _, approach := range []string{"original", "buffer"} {
				b.Run(approach, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						var text string
						var err error
						if approach == "buffer" {
							text, err = bufferedPortableReplay(fixture)
						} else {
							text, err = legacyPortableReplay(fixture)
						}
						if err != nil || text != want {
							b.Fatalf("replay differs from reference: %v", err)
						}
					}
				})
			}
		})
	}
}

func BenchmarkPortableReplayFragmented(b *testing.B) {
	const pairs = 131072
	fixture := metricsBenchmarkCase{
		text: strings.Repeat("ab", pairs),
		changes: []json.RawMessage{json.RawMessage("[" +
			strings.TrimSuffix(strings.Repeat("[1],1,", pairs), ",") + "]")},
	}
	want := strings.Repeat("b", pairs)
	for _, approach := range []string{"original", "buffer"} {
		b.Run(approach, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var text string
				var err error
				if approach == "buffer" {
					text, err = bufferedPortableReplay(fixture)
				} else {
					text, err = legacyPortableReplay(fixture)
				}
				if err != nil || text != want {
					b.Fatalf("fragmented replay differs from reference: %v", err)
				}
			}
		})
	}
}

func legacyPortableReplay(fixture metricsBenchmarkCase) (string, error) {
	text := fixture.text
	for _, raw := range fixture.changes {
		result, err := Apply(text, raw)
		if err != nil {
			return "", err
		}
		text = result.Text
	}
	return text, nil
}

func bufferedPortableReplay(fixture metricsBenchmarkCase) (string, error) {
	replay, err := NewReplay(fixture.text)
	if err != nil {
		return "", err
	}
	for _, raw := range fixture.changes {
		if _, err := replay.Apply(raw); err != nil {
			return "", err
		}
	}
	return replay.Text(), nil
}
