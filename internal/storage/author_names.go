package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

// authorPoint identifies either a journal event or the first revision of an edit group.
type authorPoint struct {
	event, revision int64
}

// Read only the authors and cuts requested by the caller. The ordered window
// carries the last rename forward to each cut, including a rename at that cut.
// Edit batches and rename events retain this metadata after edit compaction.
const authorPoints = "WITH requested(event_seq, revision) AS (VALUES "

const selectAuthorNames = `),
points AS (
  SELECT requested.*, original.seq, original.participant_id
  FROM requested JOIN room_events original ON original.room_id=$1 AND original.seq=
    CASE WHEN requested.event_seq>0 THEN requested.event_seq ELSE (
      SELECT batch.event_seq FROM edit_batches batch
      WHERE batch.room_id=$1 AND batch.base_revision<requested.revision
      ORDER BY batch.base_revision DESC LIMIT 1
    ) END
),
author_limits AS (
  SELECT participant_id,MAX(seq) AS through_seq FROM points GROUP BY participant_id
),
timeline AS (
  SELECT participant_id,seq,event_seq,revision,NULL AS rename_seq FROM points
  UNION ALL
  SELECT renamed.participant_id,renamed.seq,NULL,NULL,renamed.seq
  FROM room_events renamed JOIN author_limits author ON author.participant_id=renamed.participant_id
  WHERE renamed.room_id=$1 AND renamed.event_type='participant.renamed'
    AND renamed.seq<=author.through_seq
    AND renamed.seq<=(SELECT MAX(seq) FROM points)
),
named AS (
  SELECT event_seq,revision,participant_id,
    MAX(rename_seq) OVER (PARTITION BY participant_id ORDER BY seq) AS last_rename
  FROM timeline
)
SELECT named.event_seq,named.revision,COALESCE(renamed.payload->>'display_name',p.initial_display_name)
FROM named
JOIN participants p ON p.room_id=$1 AND p.id=named.participant_id
LEFT JOIN room_events renamed ON renamed.room_id=$1 AND renamed.seq=named.last_rename
WHERE named.event_seq IS NOT NULL`

func readAuthorNames(ctx context.Context, tx *sql.Tx, roomID string, points []authorPoint) (map[authorPoint]string, error) {
	if len(points) == 0 {
		return nil, nil
	}
	args := make([]any, 1, 1+2*len(points))
	args[0] = roomID
	wanted := make([]string, 0, len(points))
	for _, point := range points {
		first := len(args) + 1
		wanted = append(wanted, fmt.Sprintf("(CAST($%d AS BIGINT),CAST($%d AS BIGINT))", first, first+1))
		args = append(args, point.event, point.revision)
	}
	// Only the number of bind parameters affects the SQL text.
	query := strings.Join([]string{authorPoints, strings.Join(wanted, ","), selectAuthorNames}, "")
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read names at author events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names := make(map[authorPoint]string, len(points))
	for rows.Next() {
		var point authorPoint
		var name string
		if err := rows.Scan(&point.event, &point.revision, &name); err != nil {
			return nil, fmt.Errorf("decode author name at event: %w", err)
		}
		names[point] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate names at author events: %w", err)
	}
	return names, nil
}

func projectStartAuthors(ctx context.Context, tx *sql.Tx, roomID string, events []collaboration.Event) error {
	var points []authorPoint
	var legacy []int
	for i, event := range events {
		if event.Type != executionStarted {
			continue
		}
		var started RunStarted
		if err := json.Unmarshal(event.Payload, &started); err != nil {
			return fmt.Errorf("decode execution start author: %w", err)
		}
		if started.AuthorDisplayName == "" {
			points = append(points, authorPoint{event: event.EventSeq})
			legacy = append(legacy, i)
		}
	}
	names, err := readAuthorNames(ctx, tx, roomID, points)
	if err != nil {
		return err
	}
	for i, index := range legacy {
		name := names[points[i]]
		if name == "" {
			continue
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(events[index].Payload, &payload); err != nil {
			return fmt.Errorf("decode older execution start: %w", err)
		}
		payload["author_display_name"], _ = json.Marshal(name)
		events[index].Payload, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode projected execution start: %w", err)
		}
	}
	return nil
}

type authorNames map[authorPoint]*string

func (names authorNames) addGroup(group *history.GroupSummary) {
	names[authorPoint{revision: group.FirstRevision}] = &group.AuthorDisplayName
}

func (names authorNames) project(ctx context.Context, tx *sql.Tx, roomID string) error {
	points := slices.Collect(maps.Keys(names))
	resolved, err := readAuthorNames(ctx, tx, roomID, points)
	if err != nil {
		return err
	}
	for point, target := range names {
		*target = resolved[point]
	}
	return nil
}
