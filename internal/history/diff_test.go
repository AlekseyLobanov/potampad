package history

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDiffSeparatedChanges(t *testing.T) {
	before := "prefix α\n" + strings.Repeat("unchanged λ😀\n", 12) + "suffix β\n"
	after := "prefix γ\n" + strings.Repeat("unchanged λ😀\n", 12) + "suffix δ\n"
	chunks := Diff(before, after)
	if changed := checkDiff(t, before, after, chunks); changed != 4 {
		t.Fatalf("changed %d code points, want 4", changed)
	}
	if changed := checkDiff(t, after, before, Diff(after, before)); changed != 4 {
		t.Fatalf("reverse changed %d code points, want 4", changed)
	}
}

func TestDiffLargeBlocksAndBoundedFallback(t *testing.T) {
	middle := "\nunchanged line\nother unchanged line\n"
	before := "start\n" + strings.Repeat("a", 900) + middle + strings.Repeat("b", 900) + "\nend"
	after := "start\n" + strings.Repeat("x", 900) + middle + strings.Repeat("y", 900) + "\nend"
	if changed := checkDiff(t, before, after, Diff(before, after)); changed != 3600 {
		t.Fatalf("large separate blocks changed %d code points, want 3600", changed)
	}
	for _, pair := range [][2]string{
		{"", ""},
		{"", "😀\n"},
		{"😀\n", ""},
		{"same", "same"},
		{strings.Repeat("old\n", 2000), strings.Repeat("new\n", 2000)},
		{strings.Repeat("a", 100000), strings.Repeat("b", 100000)},
	} {
		checkDiff(t, pair[0], pair[1], Diff(pair[0], pair[1]))
	}
}

func TestDiffSmallRandomMinimality(t *testing.T) {
	random := rand.New(rand.NewPCG(123, 456))
	for range 2000 {
		a, b := randomDiffText(random), randomDiffText(random)
		changed := checkDiff(t, a, b, Diff(a, b))
		if want := editDistance([]rune(a), []rune(b)); changed != want {
			t.Fatalf("diff %q to %q changed %d, want %d", a, b, changed, want)
		}
	}
}

// Independent dynamic programming oracle for small synthetic strings.
func editDistance(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i, x := range a {
		diagonal := row[0]
		row[0] = i + 1
		for j, y := range b {
			old := row[j+1]
			if x == y {
				row[j+1] = diagonal
			} else {
				row[j+1] = min(row[j], old) + 1
			}
			diagonal = old
		}
	}
	return row[len(b)]
}

func randomDiffText(random *rand.Rand) string {
	alphabet := []rune("abé😀\n")
	text := make([]rune, random.IntN(24))
	for i := range text {
		text[i] = alphabet[random.IntN(len(alphabet))]
	}
	return string(text)
}

func checkDiff(t *testing.T, before, after string, chunks []DiffChunk) int {
	t.Helper()
	var old, current strings.Builder
	changed := 0
	for _, chunk := range chunks {
		if chunk.Text == "" || !utf8.ValidString(chunk.Text) {
			t.Fatal("invalid diff chunk")
		}
		switch chunk.Type {
		case "equal":
			old.WriteString(chunk.Text)
			current.WriteString(chunk.Text)
		case "delete":
			old.WriteString(chunk.Text)
			changed += utf8.RuneCountInString(chunk.Text)
		case "insert":
			current.WriteString(chunk.Text)
			changed += utf8.RuneCountInString(chunk.Text)
		default:
			t.Fatal("invalid diff kind")
		}
	}
	if old.String() != before || current.String() != after {
		t.Fatal("diff does not reconstruct both versions")
	}
	return changed
}
