package storage

import (
	"errors"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestStorageObserver(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			var operations []string
			var failures []error
			store.SetMetricsObserver(func(operation string, elapsed time.Duration, err error) {
				if elapsed < 0 {
					t.Error("negative duration")
				}
				operations = append(operations, operation)
				failures = append(failures, err)
			})
			input := roomInput("observed-room")
			if _, err := store.Create(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Create(t.Context(), input); !errors.Is(err, ErrAliasTaken) {
				t.Fatalf("alias: %v", err)
			}
			if len(operations) != 2 || operations[0] != "create" || operations[1] != "create" || failures[0] != nil || !errors.Is(failures[1], ErrAliasTaken) {
				t.Fatalf("operations: %v %v", operations, failures)
			}
		})
	}
}
