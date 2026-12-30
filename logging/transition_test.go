package logging

import (
	"slices"
	"testing"
	"time"
)

func TestTransitionQueueBoundsAndRestarts(t *testing.T) {
	var q TransitionQueue
	entered, release := make(chan struct{}), make(chan struct{})
	var written []int
	q.Enqueue(func() {
		close(entered)
		<-release
		written = append(written, 0)
	})
	<-entered
	for i := 1; i <= MaxPendingTransitions+5; i++ {
		q.Enqueue(func() { written = append(written, i) })
	}
	pending := q.Pending()
	close(release)
	if pending != MaxPendingTransitions+1 {
		t.Errorf("pending = %d", pending)
	}
	wait := func() {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for q.Pending() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("writer did not stop")
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait()
	want := make([]int, MaxPendingTransitions+1)
	for i := range MaxPendingTransitions {
		want[i] = i
	}
	want[MaxPendingTransitions] = MaxPendingTransitions + 5
	if !slices.Equal(written, want) {
		t.Fatalf("written = %v, want %v", written, want)
	}
	q.Enqueue(func() { written = append(written, 100) })
	wait()
	if len(written) != len(want)+1 || written[len(want)] != 100 || !slices.Equal(written[:len(want)], want) {
		t.Fatal(written)
	}
}
