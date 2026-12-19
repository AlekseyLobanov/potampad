package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestJSONLines(t *testing.T) {
	in := strings.NewReader(`{"mode":"rebase","base_revision":0,"head":"b","since":[{"client_id":"b","changes":[[0,"b"]]}],"updates":[{"client_id":"a","changes":[[0,"a"]]}]}
{"mode":"strict","base_revision":0,"head":"b","since":[{"client_id":"b","changes":[[0,"b"]]}],"updates":[{"client_id":"a","changes":[[0,"a"]]}]}
{"mode":"unknown"}
not JSON
`)
	var out bytes.Buffer
	if err := run(in, &out); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&out)
	for _, want := range []struct {
		err string
		rev int64
	}{
		{"", 2}, {"stale_revision", 1}, {"invalid_request", 0}, {"invalid_request", 0},
	} {
		var got struct {
			Error        string `json:"error"`
			LastRevision int64  `json:"last_revision"`
		}
		if err := dec.Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.Error != want.err || got.LastRevision != want.rev {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
}

func TestIOErrors(t *testing.T) {
	if err := run(strings.NewReader(strings.Repeat("x", maxLineBytes+1)), &bytes.Buffer{}); err == nil {
		t.Fatal("expected long line to fail")
	}
	if err := run(strings.NewReader("{}"), brokenWriter{}); err == nil {
		t.Fatal("expected write to fail")
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) {
	return 0, bytes.ErrTooLarge
}
