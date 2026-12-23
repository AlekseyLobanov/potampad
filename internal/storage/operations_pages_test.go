package storage

import (
	"errors"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const operationPagingRooms = 103

func TestClassroomOperationsPagingAndConsistentReads(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationPaging(t, driver) })
	}
}

func checkOperationPaging(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	delta := int64(1000)
	for range operationPagingRooms {
		f.room(t, &limit)
	}
	op := f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta})
	first, err := f.store.ReadOperation(t.Context(), op.ID, 100, "")
	if err != nil || len(first.Items) != 100 || first.NextCursor == nil || first.Counters.Pending != operationPagingRooms {
		t.Fatalf("first page %+v %v", first, err)
	}
	second, err := f.store.ReadOperation(t.Context(), op.ID, 100, *first.NextCursor)
	if err != nil || len(second.Items) != 3 || second.NextCursor != nil || second.Items[0].RoomID <= first.Items[99].RoomID {
		t.Fatalf("second page %+v %v", second, err)
	}
	other := f.start(t, GroupAction{Action: "close"})
	for _, cursor := range []string{"bad", other.ID + ":" + first.Items[99].RoomID} {
		if _, err := f.store.ReadOperation(t.Context(), op.ID, 100, cursor); !errors.Is(err, collaboration.ErrInvalidRequest) {
			t.Fatalf("accepted foreign/invalid cursor: %v", err)
		}
	}
	if _, err := f.store.ReadOperation(t.Context(), op.ID, 101, ""); !errors.Is(err, collaboration.ErrInvalidRequest) {
		t.Fatalf("oversized page %v", err)
	}
	for range operationPagingRooms {
		checkReadDuringOperationCommit(t, f, op.ID)
	}
	final, err := f.store.ReadOperation(t.Context(), op.ID, 100, "")
	if err != nil || final.Counters.Succeeded != operationPagingRooms || final.State != "completed" {
		t.Fatalf("final %+v %v", final, err)
	}
}

func checkReadDuringOperationCommit(t *testing.T, f operationFixture, id string) {
	t.Helper()
	start := make(chan struct{})
	read := make(chan Operation, 1)
	readErr := make(chan error, 1)
	writeErr := make(chan error, 1)
	go func() {
		<-start
		op, err := f.store.ReadOperation(t.Context(), id, 100, "")
		read <- op
		readErr <- err
	}()
	go func() { <-start; _, err := f.worker.ApplyNext(t.Context(), id); writeErr <- err }()
	close(start)
	op := <-read
	rerr, werr := <-readErr, <-writeErr
	if rerr != nil || werr != nil {
		t.Fatalf("overlapping read/write: %v %v", rerr, werr)
	}
	checkOperationReadSnapshot(t, op)
}

func checkOperationReadSnapshot(t *testing.T, op Operation) {
	t.Helper()
	c := op.Counters
	if c.Total != operationPagingRooms || c.Pending+c.Succeeded != c.Total || c.Conflict+c.Skipped+c.Stopped != 0 {
		t.Fatalf("inconsistent counters %+v", op)
	}
	if (c.Pending == 0) != (op.State == "completed") || (c.Pending == 0) != (op.FinishedAt != nil) {
		t.Fatalf("header/counters inconsistent %+v", op)
	}
	var succeeded, pending int64
	for _, item := range op.Items {
		switch item.Status {
		case operationSucceeded:
			succeeded++
		case "pending":
			pending++
		default:
			t.Fatalf("unexpected item %+v", item)
		}
	}
	missing := int64(operationPagingRooms - len(op.Items))
	if c.Succeeded < succeeded || c.Succeeded > succeeded+missing || c.Pending < pending || c.Pending > pending+missing {
		t.Fatalf("items/counters inconsistent %+v", op)
	}
}

func TestClassroomOperationsPendingJobPages(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			f.room(t, nil)
			for range 129 {
				f.start(t, GroupAction{Action: "close"})
			}
			first, err := f.store.PendingOperationsAfter(t.Context(), "")
			if err != nil || len(first) != 128 {
				t.Fatalf("pending page1 length%d %v", len(first), err)
			}
			last, err := f.store.PendingOperationsAfter(t.Context(), first[len(first)-1])
			if err != nil || len(last) != 1 || last[0] <= first[len(first)-1] {
				t.Fatalf("pending page2 %v %v", last, err)
			}
			end, err := f.store.PendingOperationsAfter(t.Context(), last[0])
			if err != nil || len(end) != 0 {
				t.Fatalf("pending pageend %v %v", end, err)
			}
		})
	}
}
