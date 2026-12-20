package transport

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"example.com/potampad/backend/internal/realtime"
	"github.com/gin-gonic/gin"
	"modernc.org/sqlite"
	sqlitecode "modernc.org/sqlite/lib"
)

type observation struct {
	count atomic.Uint64
	nanos atomic.Int64
}

func (o *observation) observe(since time.Time) {
	o.nanos.Add(int64(time.Since(since)))
	o.count.Add(1)
}

type serviceMetrics struct {
	hub                        *realtime.Hub
	batches                    sync.Map
	commit, replay, export     observation
	ws, sse, replayedSSE, busy atomic.Uint64
}

func (m *serviceMetrics) batch(transport string, since time.Time, err error) {
	if m == nil {
		return
	}
	outcome := "accepted"
	if err != nil {
		_, outcome, _ = roomOutcome(err)
		if storageErr, ok := errors.AsType[*sqlite.Error](err); ok {
			switch storageErr.Code() & 0xff {
			case sqlitecode.SQLITE_BUSY, sqlitecode.SQLITE_LOCKED:
				m.busy.Add(1)
			}
		}
	} else {
		m.commit.observe(since)
	}
	key := fmt.Sprintf("potampad_batches_total{transport=%q,outcome=%q}", transport, outcome)
	count, _ := m.batches.LoadOrStore(key, &atomic.Uint64{})
	count.(*atomic.Uint64).Add(1)
}

func (m *serviceMetrics) stream(transport string, replayed bool, since time.Time) {
	if m == nil {
		return
	}
	m.replay.observe(since)
	if transport == "ws" {
		m.ws.Add(1)
		return
	}
	m.sse.Add(1)
	if replayed {
		m.replayedSSE.Add(1)
	}
}

func (m *serviceMetrics) serve(c *gin.Context) {
	var out strings.Builder
	rooms, connections := m.hub.Counts()
	fmt.Fprintf(&out, "potampad_connected_rooms %d\npotampad_connections %d\n", rooms, connections)
	fmt.Fprintf(&out, "potampad_streams_total{transport=\"ws\"} %d\npotampad_streams_total{transport=\"sse\"} %d\n", m.ws.Load(), m.sse.Load())
	fmt.Fprintf(&out, "potampad_sse_replay_total %d\npotampad_sqlite_busy_total %d\n", m.replayedSSE.Load(), m.busy.Load())
	out.WriteString("# TYPE potampad_batches_total counter\n")
	m.batches.Range(func(key, value any) bool {
		fmt.Fprintf(&out, "%s %d\n", key, value.(*atomic.Uint64).Load())
		return true
	})
	writeObservation(&out, "potampad_batch_duration_seconds", &m.commit)
	writeObservation(&out, "potampad_stream_bootstrap_duration_seconds", &m.replay)
	writeObservation(&out, "potampad_export_duration_seconds", &m.export)
	c.Header("Cache-Control", noStore)
	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(out.String()))
}

func writeObservation(out *strings.Builder, name string, sample *observation) {
	fmt.Fprintf(out, "# TYPE %s summary\n%s_count %d\n%s_sum %.9f\n", name, name, sample.count.Load(), name, time.Duration(sample.nanos.Load()).Seconds())
}
