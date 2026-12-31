package testdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const databaseMode = 0o600

var errUncheckpointedWAL = errors.New("SQLite template has uncheckpointed WAL")

// Template caches a closed, fully checkpointed database for one test process.
type Template struct {
	once sync.Once
	data []byte
	err  error
}

// Copy prepares the template once and writes an independent database to path.
// Prepare must close all database connections before returning.
func (t *Template) Copy(ctx context.Context, path string, prepare func(context.Context, string) error) error {
	t.once.Do(func() { t.data, t.err = prepareTemplate(ctx, prepare) })
	if t.err != nil {
		return t.err
	}
	if err := os.WriteFile(path, t.data, databaseMode); err != nil {
		return fmt.Errorf("copy SQLite template: %w", err)
	}
	return nil
}

func prepareTemplate(ctx context.Context, prepare func(context.Context, string) error) ([]byte, error) {
	dir, err := os.MkdirTemp("", "potampad-sqlite-template-")
	if err != nil {
		return nil, fmt.Errorf("create SQLite template directory: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.db")
	if err := prepare(ctx, path); err != nil {
		return nil, err
	}
	wal, err := os.Stat(path + "-wal")
	if err == nil && wal.Size() != 0 {
		return nil, errUncheckpointedWAL
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect SQLite template WAL: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read SQLite template: %w", err)
	}
	return data, nil
}
