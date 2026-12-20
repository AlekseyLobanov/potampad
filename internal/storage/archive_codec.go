package storage

import (
	"bytes"
	"compress/zlib"
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"io"
)

const (
	archiveReadRevisions = 512
	archiveFormat        = 1
	archiveLimit         = 256 << 10
	archiveHeader        = 16 // Two signed 64-bit fields.
)

// SnapshotCompression uses MinBytes=0 to retain the legacy text representation.
type SnapshotCompression struct {
	MinBytes          int
	MinSavingsPercent int
}

func (c SnapshotCompression) compress(text string) ([]byte, error) {
	if c.MinBytes < 1 || len(text) < c.MinBytes || len(text) > archiveLimit {
		return nil, nil
	}
	blob, err := archiveCompress([]byte(text))
	if err != nil {
		return nil, err
	}
	if !archiveSavings(len(text), len(blob)+snapshotArchiveOverhead, c.MinSavingsPercent) {
		return nil, nil
	}
	return blob, nil
}

func archiveCompress(raw []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer, err := zlib.NewWriterLevel(&buffer, zlib.BestSpeed)
	if err != nil {
		return nil, fmt.Errorf("start archive compression: %w", err)
	}
	if _, err := writer.Write(raw); err != nil {
		return nil, fmt.Errorf("compress archive: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finish archive compression: %w", err)
	}
	return buffer.Bytes(), nil
}

func archiveInflate(blob []byte, size int) ([]byte, error) {
	if size < 1 || size > archiveLimit || len(blob) >= size {
		return nil, fmt.Errorf("invalid archive size: %w", errDatabase)
	}
	source := bytes.NewReader(blob)
	reader, err := zlib.NewReader(source)
	if err != nil {
		return nil, fmt.Errorf("open compressed archive: %w", err)
	}
	defer func() { _ = reader.Close() }()
	raw, err := io.ReadAll(io.LimitReader(reader, int64(size)+1))
	if err != nil {
		return nil, fmt.Errorf("inflate archive: %w", err)
	}
	if len(raw) != size || source.Len() != 0 {
		return nil, fmt.Errorf("archive length mismatch: %w", errDatabase)
	}
	return raw, nil
}

type archiveRecord struct {
	Sequence int64
	Length   int64
}

func appendArchiveEvent(raw []byte, seq int64, payload []byte) ([]byte, error) {
	header, err := binary.Append(raw, binary.BigEndian, archiveRecord{Sequence: seq, Length: int64(len(payload))})
	if err != nil {
		return nil, fmt.Errorf("encode archive event header: %w", err)
	}
	return append(header, payload...), nil
}

func decodeArchiveBlock(first, last int64, blob []byte, size int) (map[int64][]byte, error) {
	raw, err := archiveInflate(blob, size)
	if err != nil {
		return nil, err
	}
	if raw[0] != archiveFormat {
		return nil, fmt.Errorf("unknown archive block version: %w", errDatabase)
	}
	raw = raw[1:]
	result := make(map[int64][]byte)
	previous := first - 1
	for len(raw) >= archiveHeader {
		var record archiveRecord
		if _, err := binary.Decode(raw, binary.BigEndian, &record); err != nil {
			return nil, fmt.Errorf("decode archive event header: %w", err)
		}
		raw = raw[archiveHeader:]
		seq, length := record.Sequence, record.Length
		if seq <= previous || seq > last || (len(result) == 0 && seq != first) || length < 1 || length > int64(len(raw)) {
			return nil, fmt.Errorf("invalid archive event record: %w", errDatabase)
		}
		result[seq] = raw[:length:length]
		raw, previous = raw[length:], seq
	}
	if len(raw) != 0 || len(result) == 0 || previous != last {
		return nil, fmt.Errorf("incomplete archive event block: %w", errDatabase)
	}
	return result, nil
}

type eventArchive map[int64]map[int64][]byte

func (a eventArchive) payload(first sql.NullInt64, seq int64, original []byte) ([]byte, error) {
	if !first.Valid {
		return original, nil
	}
	if payload := a[first.Int64][seq]; len(payload) > 0 {
		return payload, nil
	}
	return nil, fmt.Errorf("archived event missing from its block: %w", errDatabase)
}

const (
	archiveByEvent = `
SELECT first_seq,last_seq,raw_size,content FROM room_archive_blocks
WHERE room_id=$1 AND first_seq<=$3 AND last_seq>=$2
  AND first_seq>=COALESCE((SELECT max(first_seq) FROM room_archive_blocks WHERE room_id=$1 AND first_seq<=$2),0)`
	archiveByRevision = `
SELECT first_seq,last_seq,raw_size,content FROM room_archive_blocks
WHERE room_id=$1 AND base_revision<$3 AND last_revision>$2
  AND base_revision>=COALESCE((SELECT max(base_revision) FROM room_archive_blocks WHERE room_id=$1 AND base_revision<=$2),0)`
)

func loadEventArchive(ctx context.Context, tx *sql.Tx, closed bool, room string, first, last int64, query string) (eventArchive, error) {
	if !closed || first > last {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, query, room, first, last)
	if err != nil {
		return nil, fmt.Errorf("select archived event range: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make(eventArchive)
	for rows.Next() {
		var start, end int64
		var size int
		var blob []byte
		if err := rows.Scan(&start, &end, &size, &blob); err != nil {
			return nil, fmt.Errorf("scan archive block: %w", err)
		}
		events, err := decodeArchiveBlock(start, end, blob, size)
		if err != nil {
			return nil, err
		}
		result[start] = events
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate archives: %w", err)
	}
	return result, nil
}

func readSnapshot(ctx context.Context, tx *sql.Tx, room string, through int64) (int64, string, error) {
	var revision int64
	var text string
	var size sql.NullInt64
	var blob []byte
	err := tx.QueryRowContext(ctx, `
SELECT revision,content,archived_size,archived_content FROM snapshots
WHERE room_id=$1 AND revision<=$2 ORDER BY revision DESC LIMIT 1`, room, through).
		Scan(&revision, &text, &size, &blob)
	if err != nil {
		return 0, "", fmt.Errorf("read base snapshot: %w", err)
	}
	if size.Valid {
		if text != "" || size.Int64 < 1 || size.Int64 > archiveLimit {
			return 0, "", fmt.Errorf("invalid archived snapshot: %w", errDatabase)
		}
		raw, err := archiveInflate(blob, int(size.Int64))
		if err != nil {
			return 0, "", err
		}
		return revision, string(raw), nil
	}
	if blob != nil {
		return 0, "", fmt.Errorf("missing archived snapshot size: %w", errDatabase)
	}
	return revision, text, nil
}
