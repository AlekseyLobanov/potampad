package collaboration

import (
	"fmt"
	"strings"
	"testing"
)

// BenchmarkAccept measures one server-side push, including decoding and
// applying the canonical changes. All peers type at the same UTF-16 offset.
// The ASCII prefix size is in bytes. The emoji occupies two UTF-16 units.
func BenchmarkAccept(b *testing.B) {
	for _, size := range []int{4096, 240 << 10} {
		for _, lag := range []int{0, 8, 64, MaxRebaseRevisions} {
			for _, batch := range []int{1, 8} {
				name := fmt.Sprintf("prefix=%d/lag=%d/batch=%d", size, lag, batch)
				b.Run(name, func(b *testing.B) {
					benchmarkAcceptPush(b, size, lag, batch)
				})
			}
		}
	}
}

func benchmarkAcceptPush(b *testing.B, size, lag, batch int) {
	b.Helper()
	prefix := strings.Repeat("a", size) + "😀"
	head := Head{Text: prefix + strings.Repeat("r", lag), Revision: int64(lag)}
	since := make([]Update, lag)
	for i := range since {
		since[i] = update("peer", fmt.Sprintf(`[%d,[0,"r"]]`, size+2+i))
	}
	req := Push{Mode: RebaseRevisions, Updates: make([]Update, batch)}
	for i := range req.Updates {
		req.Updates[i] = update("local", fmt.Sprintf(`[%d,[0,"x"]]`, size+2+i))
	}
	want := head.Text + strings.Repeat("x", batch)
	b.ReportAllocs()
	var got Accepted
	var err error
	for b.Loop() {
		got, err = Accept(head, req, since)
		if err != nil {
			b.Fatal(err)
		}
	}
	if got.Text != want || got.LastRevision != head.Revision+int64(batch) || len(got.Updates) != batch {
		b.Fatalf("unexpected result: revision=%d updates=%d bytes=%d", got.LastRevision, len(got.Updates), len(got.Text))
	}
}
