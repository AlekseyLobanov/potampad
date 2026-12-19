package changeset

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
	"unicode/utf16"
)

func TestCMVectors(t *testing.T) {
	// F01, frontend d423472978f800e1396a8b0b72d1c9678ae8339d.
	data, err := os.ReadFile("testdata/cm.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name, Before, After, CMVersion string
		Changes                        json.RawMessage
		Added, Deleted                 int
		Portable                       []PortableChange
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("empty fixture corpus")
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			if v.CMVersion != "6.7.6" {
				t.Fatalf("unexpected CodeMirror version %s", v.CMVersion)
			}
			got, err := Apply(v.Before, v.Changes)
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != v.After || got.Added != v.Added || got.Deleted != v.Deleted || !reflect.DeepEqual(got.Portable, v.Portable) {
				t.Fatalf("got %+v, want text %q, added %d, deleted %d, portable %+v", got, v.After, v.Added, v.Deleted, v.Portable)
			}
			if replayed := replayPortable(v.Before, got.Portable); replayed != v.After {
				t.Fatalf("portable replay = %q, want %q", replayed, v.After)
			}
		})
	}
}

func TestRejectInvalidChangeSet(t *testing.T) {
	for _, tc := range []struct{ name, before, changes string }{
		{"lone high surrogate", "", `[[0,"\uD800x"]]`},
		{"lone low surrogate", "", `[[0,"\uDC00"]]`},
		{"mismatched surrogate", "", `[[0,"\uD800\u0000"]]`},
		{"NUL", "", `[[0,"\u0000"]]`},
		{"CR", "", `[[0,"\r"]]`},
		{"noncanonical line", "", `[[0,"line\ninside"]]`},
		{"invalid UTF-8 insert", "", "[[0,\"\xff\"]]"},
		{"invalid UTF-8 base", "\xff", "[1]"},
		{"NUL base", "\x00", "[1]"},
		{"CR base", "\r", "[1]"},
		{"short", "ab", "[1]"},
		{"long", "a", "[2]"},
		{"split surrogate retained", "😀", "[1,1]"},
		{"split surrogate deleted", "😀", "[[1],1]"},
		{"non-array", "", "null"},
		{"missing length", "", "[[]]"},
		{"non-string", "", "[[0,null]]"},
		{"negative", "", "[-1]"},
		{"fractional", "", "[0.5]"},
		{"overflow", "", "[9999999999999999999999]"},
		{"trailing data", "", "[] 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Apply(tc.before, json.RawMessage(tc.changes)); err == nil {
				t.Fatal("invalid changes accepted")
			}
		})
	}
}

func TestAdjacentAndEscapedChanges(t *testing.T) {
	raw := json.RawMessage(`[[0,"\ud83d\ude00"],[0,"\\uD800"],[1,"é",""],1]`)
	got, err := Apply("ab", raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []PortableChange{{From: 0, To: 1, Insert: "😀\\uD800é\n"}}
	if got.Text != "😀\\uD800é\nb" || !reflect.DeepEqual(got.Portable, want) {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func FuzzApply(f *testing.F) {
	f.Add("a😀b", []byte(`[1,[2,"а"],1]`))
	f.Add("", []byte("[]"))
	f.Add("ab", []byte(`[[1,"\ud800"],1]`))
	f.Fuzz(func(t *testing.T, before string, raw []byte) {
		got, err := Apply(before, raw)
		if err == nil && replayPortable(before, got.Portable) != got.Text {
			t.Fatal("portable replay differs from apply")
		}
	})
}

func replayPortable(text string, ops []PortableChange) string {
	units := utf16.Encode([]rune(text))
	for _, op := range slices.Backward(ops) {
		replaced := append([]uint16(nil), units[:op.From]...)
		replaced = append(replaced, utf16.Encode([]rune(op.Insert))...)
		units = append(replaced, units[op.To:]...)
	}
	return string(utf16.Decode(units))
}
