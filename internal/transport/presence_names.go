package transport

import (
	"hash/maphash"
	"sync"
	"sync/atomic"
)

// A registration must read the name and insert the client on the same side of
// the rename commit. Sharding keeps unrelated rooms from sharing a single lock
// and bounds memory even when all clients in a room leave.
type presenceNameLocks struct {
	once   sync.Once
	seed   maphash.Seed
	shards [64]presenceNameLock
}

type presenceNameLock struct {
	sync.Mutex
	// A handshake runs outside the lock. Refresh its account only if a
	// rename could have happened between the initial read and registration.
	epoch atomic.Uint64
}

func (l *presenceNameLocks) forRoom(alias string) *presenceNameLock {
	l.once.Do(func() { l.seed = maphash.MakeSeed() })
	return &l.shards[maphash.String(l.seed, alias)%uint64(len(l.shards))]
}

func (l *presenceNameLocks) lock(alias string) func() {
	shard := l.forRoom(alias)
	shard.Lock()
	return shard.Unlock
}
