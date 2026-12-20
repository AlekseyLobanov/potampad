package history

type DiffChunk struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type DiffResult struct {
	FromRevision int64       `json:"from_revision"`
	ToRevision   int64       `json:"to_revision"`
	Chunks       []DiffChunk `json:"chunks"`
}

func Diff(before, after string) []DiffChunk {
	a, b := []rune(before), []rune(after)
	var prefix, suffix int
	shortest := min(len(a), len(b))
	for prefix < shortest && a[prefix] == b[prefix] {
		prefix++
	}
	for suffix < shortest-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	const maxChunks = 4
	chunks := make([]DiffChunk, 0, maxChunks)
	chunks = addChunk(chunks, "equal", a[:prefix])
	chunks = addChunk(chunks, "delete", a[prefix:len(a)-suffix])
	chunks = addChunk(chunks, "insert", b[prefix:len(b)-suffix])
	return addChunk(chunks, "equal", a[len(a)-suffix:])
}

func addChunk(chunks []DiffChunk, kind string, text []rune) []DiffChunk {
	if len(text) > 0 {
		return append(chunks, DiffChunk{Type: kind, Text: string(text)})
	}
	return chunks
}
