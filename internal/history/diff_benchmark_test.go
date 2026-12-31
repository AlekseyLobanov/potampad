package history

import (
	"strings"
	"testing"
)

func BenchmarkHistoryDiff(b *testing.B) {
	for _, size := range []struct {
		name string
		text string
	}{
		{"small", strings.Repeat("unchanged λ😀 line\n", 200)},
		{"large", strings.Repeat("unchanged λ😀 line\n", 12000)},
	} {
		b.Run(size.name, func(b *testing.B) {
			for _, scenario := range []struct{ name, before, after string }{
				{"one_edit", size.text + "a", size.text + "b"},
				{"distant", "a" + size.text + "b", "x" + size.text + "y"},
				{"large_blocks", strings.Repeat("a", 900) + "\n" + size.text + strings.Repeat("b", 900), strings.Repeat("x", 900) + "\n" + size.text + strings.Repeat("y", 900)},
				{"disjoint", strings.Repeat("a", len(size.text)), strings.Repeat("b", len(size.text))},
			} {
				b.Run(scenario.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if len(Diff(scenario.before, scenario.after)) == 0 {
							b.Fatal("empty diff")
						}
					}
				})
			}
		})
	}
}
