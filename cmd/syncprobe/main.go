package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const (
	maxLineBytes   = 8 << 20
	invalidRequest = "invalid_request"
)

type request struct {
	Mode         string                 `json:"mode"`
	BaseRevision int64                  `json:"base_revision"`
	Head         string                 `json:"head"`
	Updates      []collaboration.Update `json:"updates"`
	Since        []collaboration.Update `json:"since"`
}

type failure struct {
	Error        string `json:"error"`
	LastRevision int64  `json:"last_revision"`
}

type success struct {
	LastRevision int64                  `json:"last_revision"`
	Updates      []collaboration.Update `json:"updates"`
}

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, maxLineBytes)
	encoder := json.NewEncoder(out)
	for lines.Scan() {
		if err := encoder.Encode(handle(lines.Bytes())); err != nil {
			return fmt.Errorf("write probe response: %w", err)
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read probe request: %w", err)
	}
	return nil
}

func handle(line []byte) any {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		return failure{Error: invalidRequest}
	}
	var mode collaboration.Mode
	switch req.Mode {
	case "rebase":
		mode = collaboration.RebaseBatch
	case "rebase_revisions":
		mode = collaboration.RebaseRevisions
	case "strict":
		mode = collaboration.Strict
	default:
		return failure{Error: invalidRequest}
	}
	revision := req.BaseRevision + int64(len(req.Since))
	accepted, err := collaboration.Accept(
		collaboration.Head{Text: req.Head, Revision: revision},
		collaboration.Push{BaseRevision: req.BaseRevision, Updates: req.Updates, Mode: mode},
		req.Since,
	)
	if errors.Is(err, collaboration.ErrStaleRevision) {
		return failure{Error: "stale_revision", LastRevision: revision}
	}
	if err != nil {
		return failure{Error: invalidRequest, LastRevision: revision}
	}
	return success{LastRevision: accepted.LastRevision, Updates: accepted.Updates}
}
