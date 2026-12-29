package collaboration

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
)

func update(clientID, raw string) Update {
	return Update{ClientID: clientID, Changes: json.RawMessage(raw)}
}

func TestConvergence(t *testing.T) {
	tests := []struct {
		name, head, want string
		since, pending   []Update
	}{
		{
			name: "same-position multi-update UTF-16 insert",
			head: "😀", want: "😀бc",
			since:   []Update{update("b", `[[0,"😀"]]`)},
			pending: []Update{update("a", `[[0,"б"]]`), update("a", `[1,[0,"c"]]`)},
		},
		{
			name: "remote spans several local replacements",
			head: "aYZ", want: "a1Y2Z",
			since:   []Update{update("b", `[1,[4,"Y"],1]`)},
			pending: []Update{update("a", `[1,[1,"1"],1,[1,"2"],2]`)},
		},
		{
			name: "remote insertion inside local delete",
			head: "abXcd", want: "aXd",
			since:   []Update{update("b", `[2,[0,"X"],2]`)},
			pending: []Update{update("a", `[1,[2],1]`)},
		},
		{
			name: "same-client prefix already accepted",
			head: "abc", want: "abcd",
			since:   []Update{update("a", `[2,[0,"c"]]`)},
			pending: []Update{update("a", `[2,[0,"c"]]`), update("a", `[3,[0,"d"]]`)},
		},
		{
			name: "same-client prefix already mapped over remote",
			head: "ba", want: "bac",
			since:   []Update{update("b", `[[0,"b"]]`), update("a", `[1,[0,"a"]]`)},
			pending: []Update{update("a", `[[0,"a"]]`), update("a", `[1,[0,"c"]]`)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			revision := int64(len(tc.since))
			got, err := Accept(Head{Text: tc.head, Revision: revision}, Push{Updates: tc.pending}, tc.since)
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != tc.want || got.LastRevision != revision+int64(len(got.Updates)) {
				t.Fatalf("got %+v, want text %q", got, tc.want)
			}
		})
	}
}

func TestEmptyRebase(t *testing.T) {
	got, err := Accept(Head{Text: "ab", Revision: 1}, Push{Updates: []Update{update("a", `[2,[1]]`)}}, []Update{update("b", `[2,[1]]`)})
	if err != nil {
		t.Fatal(err)
	}
	if got.LastRevision != 2 || got.Text != "ab" || len(got.Updates) != 1 || string(got.Updates[0].Changes) != "[2]" {
		t.Fatalf("empty update must occupy one revision: %+v", got)
	}
}

func TestMixedRTT(t *testing.T) {
	// The fast client gets a new batch in before every slow client's request.
	// An advancing head must not starve the slow client under rebase.
	head := Head{}
	for i := range 12 {
		before := head
		fast := Push{BaseRevision: before.Revision, Updates: []Update{update("fast", insertAtStart(before.Text, "f"))}}
		fastAccept, err := Accept(head, fast, nil)
		if err != nil {
			t.Fatal(err)
		}
		head = Head{Text: fastAccept.Text, Revision: fastAccept.LastRevision}
		slow := Push{BaseRevision: before.Revision, Updates: []Update{update("slow", insertAtStart(before.Text, "s"))}, Mode: Strict}
		if _, err := Accept(head, slow, fastAccept.Updates); !errors.Is(err, ErrStaleRevision) {
			t.Fatalf("round %d: strict accepted stale base: %v", i, err)
		}
		slow.Mode = RebaseRevisions
		got, err := Accept(head, slow, fastAccept.Updates)
		if err != nil {
			t.Fatal(err)
		}
		head = Head{Text: got.Text, Revision: got.LastRevision}
	}
	if head.Text != strings.Repeat("fs", 12) || head.Revision != 24 {
		t.Fatalf("slow updates failed to keep up: %+v", head)
	}
}

func insertAtStart(text, insert string) string {
	data, err := json.Marshal([]any{[]any{0, insert}, len(text)})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestInvalidPush(t *testing.T) {
	valid := []Update{update("a", "[1]")}
	for _, tc := range []struct {
		name string
		head Head
		req  Push
		over []Update
		want error
	}{
		{"missing suffix", Head{"a", 1}, Push{Updates: valid}, nil, ErrStaleRevision},
		{"future", Head{"a", 0}, Push{BaseRevision: 1, Updates: valid}, nil, ErrStaleRevision},
		{"empty", Head{"", 0}, Push{}, nil, ErrInvalidRequest},
		{"invalid text", Head{"\x00", 0}, Push{Updates: valid}, nil, ErrInvalidRequest},
		{"missing author", Head{"a", 0}, Push{Updates: []Update{update("", "[1]")}}, nil, ErrInvalidRequest},
		{"range above limit", Head{"a", 0}, Push{Updates: []Update{update("a", "[8388609]")}}, nil, ErrInvalidRequest},
		{"negative", Head{"", 0}, Push{BaseRevision: -1, Updates: valid}, nil, ErrInvalidRequest},
		{"inconsistent suffix", Head{"a", 1}, Push{Updates: valid}, []Update{update("b", "[2]")}, ErrInvalidRequest},
		{"inconsistent pending", Head{"a", 0}, Push{Updates: []Update{update("a", "[2]")}}, nil, ErrInvalidRequest},
		{"invalid suffix JSON", Head{"a", 1}, Push{Updates: valid}, []Update{update("b", "null")}, ErrInvalidRequest},
		{"invalid pending JSON", Head{"a", 0}, Push{Updates: []Update{update("a", "null")}}, nil, ErrInvalidRequest},
		{"split surrogate", Head{"😀", 0}, Push{Updates: []Update{update("a", "[1,1]")}}, nil, ErrInvalidRequest},
		{"inconsistent client", Head{"a", 0}, Push{Updates: []Update{update("a", "[1]"), update("b", "[1]")}}, nil, ErrInvalidRequest},
		{"over revision limit", Head{"a", 513}, Push{Updates: valid}, nil, ErrStaleRevision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Accept(tc.head, tc.req, tc.over); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCodeMirrorRebase(t *testing.T) {
	// CodeMirror state 6.7.6 and collab 6.1.1, seed 9375421.
	data, err := os.Open("testdata/rebase.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := data.Close(); err != nil {
			t.Error(err)
		}
	}()
	lines := bufio.NewScanner(data)
	count := 0
	for lines.Scan() {
		count++
		var fixture struct {
			Name, Head, Text          string
			Sequential                bool
			Since, Pending, Canonical []Update
		}
		if err := json.Unmarshal(lines.Bytes(), &fixture); err != nil {
			t.Fatal(err)
		}
		t.Run(fixture.Name, func(t *testing.T) {
			mode := RebaseBatch
			if fixture.Sequential {
				mode = RebaseRevisions
			}
			head := Head{Text: fixture.Head, Revision: int64(len(fixture.Since))}
			got, err := Accept(head, Push{Updates: fixture.Pending, Mode: mode}, fixture.Since)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Updates, fixture.Canonical) || got.Text != fixture.Text {
				t.Fatalf("got %+v, want text %q, want operations %+v", got, fixture.Text, fixture.Canonical)
			}
		})
	}
	if count == 0 {
		t.Fatal("empty rebase corpus")
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestProbeRetryPrefix(t *testing.T) {
	for _, mode := range []Mode{RebaseBatch, RebaseRevisions} {
		head := Head{Text: "b", Revision: 2}
		since := []Update{update("a", `[[0,"a"]]`), update("b", `[[1,"b"]]`)}
		req := Push{Updates: []Update{since[0]}, Mode: mode}
		retry, err := Accept(head, req, since)
		if err != nil {
			t.Fatal(err)
		}
		if retry.LastRevision != head.Revision || retry.Text != head.Text || len(retry.Updates) != 0 {
			t.Fatalf("mode %d: duplicate retry became a new edit: %+v", mode, retry)
		}
		req.Updates = []Update{update("a", `[[0,"wrong length"]]`)}
		if _, err := Accept(head, req, since); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("mode %d: conflicting prefix length accepted: %v", mode, err)
		}
	}
	head := Head{Text: "ba", Revision: 2}
	since := []Update{update("b", `[[0,"b"]]`), update("a", `[1,[0,"a"]]`)}
	req := Push{Updates: []Update{update("a", `[[0,"wrong length"]]`)}}
	if _, err := Accept(head, req, since); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("conflicting mapped prefix length accepted: %v", err)
	}
}

func FuzzAccept(f *testing.F) {
	f.Add("😀b", []byte(`[[1,"😀"],1]`), []byte(`[1,[1,"x"]]`), false)
	f.Add("ba", []byte(`[[0,"b"],1]`), []byte(`[1,[0,"x"]]`), true)
	f.Add("a", []byte(`[[0,"a"]]`), []byte(`[[0,"z"]]`), true)
	f.Fuzz(func(t *testing.T, head string, remote, local []byte, sequential bool) {
		mode := RebaseBatch
		if sequential {
			mode = RebaseRevisions
		}
		req := Push{Updates: []Update{update("a", string(local))}, Mode: mode}
		result, err := Accept(Head{Text: head, Revision: 1}, req, []Update{update("b", string(remote))})
		if err == nil {
			if result.LastRevision != 2 || len(result.Updates) != 1 {
				t.Fatalf("accepted request lost a revision: %+v", result)
			}
			replay, replayErr := changeset.Apply(head, result.Updates[0].Changes)
			if replayErr != nil || replay.Text != result.Text {
				t.Fatalf("canonical replay diverged: %v", replayErr)
			}
		}
	})
}

func TestRebaseWindow(t *testing.T) {
	suffix := make([]Update, MaxRebaseRevisions+1)
	for i := range suffix {
		suffix[i] = update("peer", "[1]")
	}
	req := Push{Updates: []Update{update("local", `[1,[0,"b"]]`)}, Mode: RebaseRevisions}
	head := Head{Text: "a", Revision: MaxRebaseRevisions}
	got, err := Accept(head, req, suffix[:MaxRebaseRevisions])
	if err != nil || got.Text != "ab" || got.LastRevision != MaxRebaseRevisions+1 {
		t.Fatalf("rebase at window limit: %+v, %v", got, err)
	}
	head.Revision++
	if _, err := Accept(head, req, suffix); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("rebase beyond window: %v", err)
	}
}

func TestLargePasteAgainstDeletion(t *testing.T) {
	// "x" + the pasted bytes reach the default document limit exactly.
	// The peer deletes the "x" before the paste reaches the authority.
	const documentLimit = 256 << 10
	buffer := strings.Repeat("a", documentLimit-6) + "\n😀"
	payload, err := json.Marshal([]any{1, []any{0, buffer[:len(buffer)-5], "😀"}})
	if err != nil {
		t.Fatal(err)
	}
	head := Head{Revision: 1}
	req := Push{Updates: []Update{{ClientID: "local", Changes: payload}}, Mode: RebaseRevisions}
	got, err := Accept(head, req, []Update{update("peer", "[[1]]")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != buffer || got.LastRevision != 2 {
		t.Fatalf("large paste changed during rebase: bytes=%d revision=%d", len(got.Text), got.LastRevision)
	}
}
