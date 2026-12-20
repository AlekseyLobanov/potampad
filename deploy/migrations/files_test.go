package migrations

import (
	"io/fs"
	"slices"
	"testing"
)

func TestEmbeddedMigrationSets(t *testing.T) {
	postgres := migrationNames(t, "postgres")
	sqlite := migrationNames(t, "sqlite")
	if len(postgres) == 0 || !slices.Equal(postgres, sqlite) {
		t.Fatalf("migration sets differ: postgres %v, sqlite %v", postgres, sqlite)
	}
}

func migrationNames(t *testing.T, driver string) []string {
	t.Helper()
	migrations, err := ForDriver(driver)
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	return names
}
