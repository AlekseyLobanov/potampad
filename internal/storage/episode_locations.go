package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
)

// Compare adjacent edits in their shared document version, using UTF-16
// positions from the canonical journal. Cache only revision numbers and the last position.
const episodeMaxLineGap = 5

func (s *Rooms) episodeBreaks(ctx context.Context, tx *sql.Tx, cut historyCut) ([]int64, error) {
	cache := s.analyticsCache
	base := episodeLocations{End: -1}
	if cache == nil || !cache.stats.Config.Enabled {
		locations, err := readEpisodeLocations(ctx, tx, cut, base)
		return locations.Distant, err
	}
	family := "episodes:" + cut.state.Room.ID
	key := fmt.Sprintf("%s:%d", family, cut.revision)
	now := time.Now()
	if cache.get(key, now, &base) {
		return base.Distant, nil
	}
	finish, err := cache.claim(key)
	if err != nil {
		return nil, err
	}
	defer finish()
	base = episodeLocations{End: -1}
	// An advancing event cut needs only the new revisions plus the suffix
	// since the snapshot preceding the cached revision. Older pinned cuts
	// independently replay from revision zero.
	if !cache.previous(family, cut.revision, now, &base) {
		base = episodeLocations{End: -1}
	}
	locations, err := readEpisodeLocations(ctx, tx, cut, base)
	if err == nil {
		cache.putVersion(key, family, cut.revision, now, 0, locations)
	}
	return locations.Distant, err
}

type episodeLocations struct {
	Distant  []int64
	Revision int64
	End      int
}

func readEpisodeLocations(ctx context.Context, tx *sql.Tx, cut historyCut, base episodeLocations) (episodeLocations, error) {
	snapshot, initial, err := readSnapshot(ctx, tx, cut.state.Room.ID, base.Revision)
	if err != nil {
		return episodeLocations{}, err
	}
	replay, err := changeset.NewReplay(initial)
	if err != nil {
		return episodeLocations{}, fmt.Errorf("initialize episode replay: %w", err)
	}
	progress := episodeReplay{replay: replay, locations: base, revision: snapshot, end: -1}
	if snapshot == base.Revision {
		progress.end = base.End
	}
	for progress.revision < cut.revision {
		through := cut.revision
		if cut.state.Room.Status == access.ClosedStatus {
			through = min(through, progress.revision+archiveReadRevisions)
		}
		err := visitRevisionBatches(ctx, tx, cut, progress.revision, through, func(batch revisionBatch) error {
			return progress.apply(batch, through)
		})
		if err != nil {
			return episodeLocations{}, err
		}
		if progress.revision != through {
			return episodeLocations{}, fmt.Errorf("incomplete episode revision range: %w", errDatabase)
		}
	}
	progress.locations.Revision, progress.locations.End = progress.revision, progress.end
	return progress.locations, nil
}

type episodeReplay struct {
	replay    *changeset.Replay
	locations episodeLocations
	revision  int64
	end       int
}

func (p *episodeReplay) apply(batch revisionBatch, through int64) error {
	for i, edit := range batch.edits {
		rev := batch.base + int64(i) + 1
		if rev <= p.revision || rev > through {
			continue
		}
		if rev != p.revision+1 {
			return fmt.Errorf("episode history contains a gap: %w", errDatabase)
		}
		end, distant, err := p.replay.ApplyWithLineGap(edit.Changes, p.end, episodeMaxLineGap)
		if err != nil {
			return fmt.Errorf("replay episode revision: %w", err)
		}
		if distant && rev > p.locations.Revision {
			p.locations.Distant = append(p.locations.Distant, rev)
		}
		p.end, p.revision = end, rev
	}
	return nil
}
