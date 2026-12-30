package logging

import "sync"

// MaxPendingTransitions bounds the waiting events per transition writer.
const MaxPendingTransitions = 16

// TransitionQueue serializes log writes outside the producer's critical path.
// The zero value is ready to use. It retains the latest event when full and
// starts only one writer, which exits as soon as the queue is empty.
type TransitionQueue struct {
	mu      sync.Mutex
	pending []func()
	writing bool
}

// Enqueue schedules a write. The caller must supply independently owned fields.
func (q *TransitionQueue) Enqueue(write func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == MaxPendingTransitions {
		q.pending[len(q.pending)-1] = write
	} else {
		q.pending = append(q.pending, write)
	}
	if !q.writing {
		q.writing = true
		go q.run()
	}
}

// Pending includes the active write, if any.
func (q *TransitionQueue) Pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := len(q.pending)
	if q.writing {
		n++
	}
	return n
}

func (q *TransitionQueue) run() {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.writing = false
			q.mu.Unlock()
			return
		}
		write := q.pending[0]
		q.pending[0] = nil
		q.pending = q.pending[1:]
		q.mu.Unlock()
		write()
	}
}
