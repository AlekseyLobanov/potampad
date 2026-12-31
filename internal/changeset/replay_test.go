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
)

func TestReplayCMVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/cm.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name, Before, After string
		Changes             json.RawMessage
		Portable            []PortableChange
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			replay, err := NewReplay(vector.Before)
			if err != nil {
				t.Fatal(err)
			}
			got, err := replay.Apply(vector.Changes)
			if err != nil || !reflect.DeepEqual(got, vector.Portable) || replay.Text() != vector.After {
				t.Fatalf("got %+v (%v), text %q; want %+v, %q", got, err, replay.Text(), vector.Portable, vector.After)
			}
		})
	}
}

func TestReplayInvalidChangesAreAtomic(t *testing.T) {
	for _, raw := range []string{
		`[1]`, `[5]`, `[2,2]`, `[1,[1],2]`, `[-1]`, `null`, `[]`,
		`[[0,"x"],2,2]`, `[[0,"\ud800"],4]`, `[1,[999999999999999999999]]`,
	} {
		t.Run(raw, func(t *testing.T) {
			replay, err := NewReplay("a😀b")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := replay.Apply(json.RawMessage(raw)); err == nil {
				t.Fatal("invalid change accepted")
			}
			if replay.Text() != "a😀b" {
				t.Fatal("invalid change mutated the document")
			}
			comparePortableReplay(t, replay, "a😀b", json.RawMessage(`[1,[2,"🌊"],1]`))
		})
	}
	for _, text := range []string{"\xff", "\r", "\x00"} {
		if _, err := NewReplay(text); err == nil {
			t.Fatal("noncanonical source accepted")
		}
	}
}

func TestReplayRandomMultiSpliceSequence(t *testing.T) {
	random := rand.New(rand.NewPCG(123, 456))
	text := "a😀é\nб𐐷z�"
	replay, err := NewReplay(text)
	if err != nil {
		t.Fatal(err)
	}
	const steps = 2000
	for range steps {
		source := []rune(text)
		cursor := 0
		groups := random.IntN(5) + 1
		sections := make([]any, 0, 2*groups+1)
		for range groups {
			from := cursor + random.IntN(len(source)-cursor+1)
			to := from + random.IntN(len(source)-from+1)
			sections = append(sections, len(utf16.Encode(source[cursor:from])))
			insert := []string{"", "abc", "😀", "éб𐐷", "\n", "�"}[random.IntN(6)]
			changed := make([]any, 1, strings.Count(insert, "\n")+2)
			changed[0] = len(utf16.Encode(source[from:to]))
			for line := range strings.SplitSeq(insert, "\n") {
				changed = append(changed, line)
			}
			sections = append(sections, changed)
			cursor = to
		}
		sections = append(sections, len(utf16.Encode(source[cursor:])))
		raw, err := json.Marshal(sections)
		if err != nil {
			t.Fatal(err)
		}
		text = comparePortableReplay(t, replay, text, raw)
	}
}

func TestReplayFragmentedDeletion(t *testing.T) {
	const pairs = 4096
	text := strings.Repeat("ab", pairs)
	replay, err := NewReplay(text)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage("[" + strings.TrimSuffix(strings.Repeat("[1],1,", pairs), ",") + "]")
	if got := comparePortableReplay(t, replay, text, raw); got != strings.Repeat("b", pairs) {
		t.Fatal("fragmented deletion retained the wrong characters")
	}
}

func TestReplayResizingSections(t *testing.T) {
	for _, raw := range []string{
		`[[1,"😀x"],[2],1,[2,"y"],1]`,
		`[[1],2,[1,"😀😀"],[2,"𐐷x"],1]`,
		`[[1,"xy"],[2,"a"],1,2,1]`,
	} {
		t.Run(raw, func(t *testing.T) {
			text := "a😀b𐐷c"
			replay, err := NewReplay(text)
			if err != nil {
				t.Fatal(err)
			}
			text = comparePortableReplay(t, replay, text, json.RawMessage(raw))
			first := utf16.RuneLen([]rune(text)[0])
			remaining := len(utf16.Encode([]rune(text))) - first
			comparePortableReplay(t, replay, text, fmt.Appendf(nil, `[[%d],%d]`, first, remaining))
		})
	}
}

func TestReplayOwnsSnapshotsAndPortableInserts(t *testing.T) {
	replay, err := NewReplay("a😀b")
	if err != nil {
		t.Fatal(err)
	}
	ops, err := replay.Apply(json.RawMessage(`[1,[2,"x"],1]`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := replay.Text()
	if _, err := replay.Apply(json.RawMessage(`[[3,"other"]]`)); err != nil {
		t.Fatal(err)
	}
	if snapshot != "axb" || len(ops) != 1 || ops[0].Insert != "x" || replay.Text() != "other" {
		t.Fatal("later revision changed a previously returned value")
	}
}

func comparePortableReplay(t *testing.T, replay *Replay, before string, raw json.RawMessage) string {
	t.Helper()
	want, err := Apply(before, raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := replay.Apply(raw)
	if err != nil || !reflect.DeepEqual(got, want.Portable) || replay.Text() != want.Text {
		t.Fatalf("%q + %s: got %+v (%v), text %q; want %+v, %q", before, raw, got, err, replay.Text(), want.Portable, want.Text)
	}
	if replayPortable(before, got) != want.Text {
		t.Fatal("portable operations do not reconstruct the document")
	}
	return want.Text
}

func FuzzPortableReplay(f *testing.F) {
	f.Add("a😀b", []byte(`[1,[2,"🌊"],1]`))
	f.Add("", []byte(`[[0,"a"],[0,"😀"]]`))
	f.Add("😀", []byte(`[1,1]`))
	f.Fuzz(func(t *testing.T, before string, raw []byte) {
		replay, initErr := NewReplay(before)
		if initErr != nil {
			return
		}
		want, err := Apply(before, raw)
		got, gotErr := replay.Apply(raw)
		if (err == nil) != (gotErr == nil) {
			t.Fatalf("validation mismatch: Apply=%v Replay=%v", err, gotErr)
		}
		if err != nil {
			if replay.Text() != before {
				t.Fatal("invalid change mutated the document")
			}
			return
		}
		if replay.Text() != want.Text || !reflect.DeepEqual(got, want.Portable) || replayPortable(before, got) != want.Text {
			t.Fatalf("got %+v, text %q; want %+v, %q", got, replay.Text(), want.Portable, want.Text)
		}
	})
}

func TestReplayLineGap(t *testing.T) {
	replay, err := NewReplay("a\nb\nc\nd\ne\nf\ng\nh")
	if err != nil {
		t.Fatal(err)
	}
	end := -1
	for _, step := range []struct {
		raw     string
		end     int
		distant bool
	}{
		{`[[0,"😀"],15]`, 2, false},
		{`[12,[0,"X"],5]`, 13, false}, // Five lines from the preceding edit.
		{`[[0,"Y"],18]`, 1, false},
		{`[16,[0,"Z"],3]`, 17, true},       // Six lines.
		{`[[0,"",""],17,[1],2]`, 18, true}, // Multi-range; insertion shifts the last change.
		{`[20]`, -1, false},                // No change has no position.
	} {
		var distant bool
		end, distant, err = replay.ApplyWithLineGap(json.RawMessage(step.raw), end, 5)
		if err != nil || end != step.end || distant != step.distant {
			t.Fatalf("line gap %s: end=%d distant=%t err=%v, want end=%d distant=%t", step.raw, end, distant, err, step.end, step.distant)
		}
	}
	if _, _, err := replay.ApplyWithLineGap(json.RawMessage(`[20]`), 21, 5); err == nil {
		t.Fatal("invalid previous position accepted")
	}
}
