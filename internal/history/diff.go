package history

import (
	"slices"
	"strings"
)

type DiffChunk struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type DiffResult struct {
	FromRevision int64       `json:"from_revision"`
	ToRevision   int64       `json:"to_revision"`
	Chunks       []DiffChunk `json:"chunks"`
}

const (
	diffDiagonalStep = 2
	diffMaxDistance  = 512
	diffWorkLimit    = 1_000_000
)

func Diff(before, after string) []DiffChunk {
	chunks := make([]DiffChunk, 0)
	budget := diffWorkLimit
	return runeDiff(chunks, []rune(before), []rune(after), &budget, true)
}

// Remove common edges even when the middle exceeds the search budget.
func runeDiff(chunks []DiffChunk, a, b []rune, budget *int, lineFallback bool) []DiffChunk {
	prefix, suffix := commonEdges(a, b)
	chunks = addChunk(chunks, "equal", string(a[:prefix]))
	middleA, middleB := a[prefix:len(a)-suffix], b[prefix:len(b)-suffix]
	switch {
	case len(middleA) == 0 || len(middleB) == 0:
		chunks = addReplacement(chunks, string(middleA), string(middleB))
	default:
		matches, ok := diffMatches(middleA, middleB, budget)
		switch {
		case ok:
			chunks = appendRuneMatches(chunks, middleA, middleB, matches)
		case lineFallback:
			chunks = lineDiff(chunks, string(middleA), string(middleB))
		default:
			chunks = addReplacement(chunks, string(middleA), string(middleB))
		}
	}
	return addChunk(chunks, "equal", string(a[len(a)-suffix:]))
}

func commonEdges[T comparable](a, b []T) (prefix, suffix int) {
	shortest := min(len(a), len(b))
	for prefix < shortest && a[prefix] == b[prefix] {
		prefix++
	}
	for suffix < shortest-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	return prefix, suffix
}

func addReplacement(chunks []DiffChunk, a, b string) []DiffChunk {
	chunks = addChunk(chunks, "delete", a)
	return addChunk(chunks, "insert", b)
}

func addChunk(chunks []DiffChunk, kind, text string) []DiffChunk {
	if text != "" {
		chunks = append(chunks, DiffChunk{Type: kind, Text: text})
	}
	return chunks
}

type diffMatch struct{ a, b, length int }

func appendRuneMatches(chunks []DiffChunk, a, b []rune, matches []diffMatch) []DiffChunk {
	x, y := 0, 0
	for _, match := range matches {
		chunks = addReplacement(chunks, string(a[x:match.a]), string(b[y:match.b]))
		x, y = match.a+match.length, match.b+match.length
		chunks = addChunk(chunks, "equal", string(a[match.a:x]))
	}
	return addReplacement(chunks, string(a[x:]), string(b[y:]))
}

// A large character-level replacement may still contain many unchanged lines.
// Match those lines, then refine each changed block with a shared rune budget.
func lineDiff(chunks []DiffChunk, before, after string) []DiffChunk {
	// With no complete lines in both middles, a second rune search would
	// repeat the failed search. Preserve the already-trimmed common edges.
	if !strings.ContainsRune(before, '\n') || !strings.ContainsRune(after, '\n') {
		return addReplacement(chunks, before, after)
	}
	a, b := strings.SplitAfter(before, "\n"), strings.SplitAfter(after, "\n")
	lineBudget := diffWorkLimit
	matches, ok := diffMatches(a, b, &lineBudget)
	if !ok || len(matches) == 0 {
		return addReplacement(chunks, before, after)
	}
	budget := diffWorkLimit
	x, y := 0, 0
	for _, match := range matches {
		chunks = runeDiff(chunks, []rune(strings.Join(a[x:match.a], "")), []rune(strings.Join(b[y:match.b], "")), &budget, false)
		x, y = match.a+match.length, match.b+match.length
		chunks = addChunk(chunks, "equal", strings.Join(a[match.a:x], ""))
	}
	return runeDiff(chunks, []rune(strings.Join(a[x:], "")), []rune(strings.Join(b[y:], "")), &budget, false)
}

// Myers' shortest edit search stores the furthest x on each diagonal for
// backtracking. Both the edit distance and total work are capped independently
// of document size. The caller can fall back to a coarser exact transformation.
func diffMatches[T comparable](a, b []T, budget *int) ([]diffMatch, bool) {
	if len(a)-len(b) > diffMaxDistance || len(b)-len(a) > diffMaxDistance {
		return nil, false
	}
	trace := make([][]int, 0, diffMaxDistance+1)
	for distance := 0; distance <= diffMaxDistance; distance++ {
		wave := make([]int, distance+1)
		for index := range wave {
			*budget--
			if *budget < 0 {
				return nil, false
			}
			x := 0
			if distance > 0 {
				x, _ = nextDiagonal(trace[distance-1], index)
			}
			y := x - (diffDiagonalStep*index - distance)
			for x < len(a) && y < len(b) && a[x] == b[y] {
				*budget--
				if *budget < 0 {
					return nil, false
				}
				x, y = x+1, y+1
			}
			wave[index] = x
			if x >= len(a) && y >= len(b) {
				return backtrackMatches(trace, len(a), len(b)), true
			}
		}
		trace = append(trace, wave)
	}
	return nil, false
}

// An insertion comes from the same wave index, a deletion from index-1.
func nextDiagonal(previous []int, index int) (x int, deletion bool) {
	if index == 0 || (index < len(previous) && previous[index-1] < previous[index]) {
		return previous[index], false
	}
	return previous[index-1] + 1, true
}

func backtrackMatches(trace [][]int, x, y int) []diffMatch {
	matches := make([]diffMatch, 0, len(trace)+1)
	for distance := len(trace); distance > 0; distance-- {
		index := (x - y + distance) / diffDiagonalStep
		startX, deletion := nextDiagonal(trace[distance-1], index)
		length := x - startX
		if length > 0 {
			matches = append(matches, diffMatch{startX, y - length, length})
		}
		x, y = startX, y-length
		if deletion {
			x--
		} else {
			y--
		}
	}
	if x > 0 {
		matches = append(matches, diffMatch{0, 0, x})
	}
	slices.Reverse(matches)
	return matches
}
