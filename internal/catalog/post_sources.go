package catalog

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

type PostGap struct {
	From   int64  `json:"from_ms"`
	To     int64  `json:"to_ms"`
	Reason string `json:"reason"`
}

type PostGapError struct{ Gaps []PostGap }

func (e *PostGapError) Error() string {
	return "the selected programme interval contains recording gaps"
}

type PostSource struct {
	ID                string    `json:"id"`
	Production        string    `json:"production_id"`
	Recording         string    `json:"recording_id"`
	RecordingRevision uint64    `json:"recording_revision"`
	AsRunRevision     uint64    `json:"asrun_revision"`
	Track             string    `json:"track"`
	Audio             string    `json:"audio_track"`
	Duration          int64     `json:"duration_ms"`
	Digest            string    `json:"sha256"`
	Gaps              []PostGap `json:"gaps"`
	Created           time.Time `json:"created_at"`
}

type PostPart struct {
	Seq      uint64
	Epoch    uint64
	From     int64
	Duration int
	Blob     Blob
}

func canPostEdit(actor Identity) bool { return actor.Role == "owner" || actor.Role == "editor" }

func (s *Store) PostSourceCandidate(ctx context.Context, actor Identity, production, track, audio string) (PostSource, []PostPart, error) {
	if !canPostEdit(actor) {
		return PostSource{}, nil, ErrDenied
	}
	if audio != "programme-mix" {
		return PostSource{}, nil, ErrInvalid
	}
	programme, err := authorizedProduction(ctx, s.db, actor, production, false, "owner", "editor")
	if err != nil {
		return PostSource{}, nil, err
	}
	recording, err := readRecording(ctx, s.db, programme.Output, actor, true, false)
	if err != nil {
		return PostSource{}, nil, err
	}
	if programme.State != "sealed" || recording.DurationMS <= 0 {
		return PostSource{}, nil, ErrConflict
	}
	stream, err := s.Playback(ctx, actor, programme.Output, true)
	if err != nil {
		return PostSource{}, nil, err
	}
	valid := false
	for _, profile := range Profiles(stream.Preset) {
		valid = valid || profile.Track == track
	}
	if !valid {
		return PostSource{}, nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.seq,p.source_epoch,p.media_ms,p.duration_ms,b.blob_key,b.bytes,b.digest
		FROM production_frames f JOIN segments p ON p.session_id=? AND p.seq=f.sequence_no
		JOIN blobs b ON b.blob_key=p.blob_key AND b.state='ready' WHERE f.production_id=? AND p.track=?
		ORDER BY p.media_ms,p.seq`, programme.Output, programme.ID, track)
	if err != nil {
		return PostSource{}, nil, err
	}
	defer rows.Close()
	parts := []PostPart{}
	for rows.Next() {
		part, err := scanPostPart(rows)
		if err != nil {
			return PostSource{}, nil, err
		}
		parts = append(parts, part)
	}
	if err := rows.Err(); err != nil {
		return PostSource{}, nil, err
	}
	gaps := []PostGap{}
	var cursor int64
	for _, part := range parts {
		if part.From > cursor {
			gaps = append(gaps, PostGap{cursor, min(part.From, recording.DurationMS), "missing_fragment"})
		}
		cursor = max(cursor, part.From+int64(part.Duration))
	}
	if cursor < recording.DurationMS {
		gaps = append(gaps, PostGap{cursor, recording.DurationMS, "missing_fragment"})
	}
	return PostSource{Production: programme.ID, Recording: recording.ID, RecordingRevision: recording.Revision,
		AsRunRevision: programme.AsRunRev, Track: track, Audio: audio, Duration: recording.DurationMS, Gaps: gaps}, parts, nil
}

func scanPostPart(row scanner) (PostPart, error) {
	var part PostPart
	var sum []byte
	err := row.Scan(&part.Seq, &part.Epoch, &part.From, &part.Duration, &part.Blob.Key, &part.Blob.Bytes, &sum)
	copy(part.Blob.Digest[:], sum)
	return part, missing(err)
}

func (s *Store) PinPostSource(ctx context.Context, actor Identity, source PostSource, parts []PostPart) (PostSource, error) {
	if !canPostEdit(actor) {
		return PostSource{}, ErrDenied
	}
	sort.Slice(source.Gaps, func(i, j int) bool { return source.Gaps[i].From < source.Gaps[j].From })
	fields, err := json.Marshal(source.Gaps)
	if err != nil {
		return PostSource{}, err
	}
	type snapshot struct {
		Sequence uint64
		Epoch    uint64
		From     int64
		Duration int
		Bytes    int64
		Sum      [32]byte
	}
	lineage := make([]snapshot, 0, len(parts))
	for _, part := range parts {
		lineage = append(lineage, snapshot{part.Seq, part.Epoch, part.From, part.Duration, part.Blob.Bytes, part.Blob.Digest})
	}
	hash := digest(struct {
		Source PostSource
		Parts  []snapshot
	}{source, lineage})
	return transaction(ctx, s, func(tx *sql.Tx) (PostSource, error) {
		programme, err := authorizedProduction(ctx, tx, actor, source.Production, true, "owner", "editor")
		if err != nil {
			return PostSource{}, err
		}
		recording, err := readRecording(ctx, tx, source.Recording, actor, true, true)
		if err != nil {
			return PostSource{}, err
		}
		if programme.State != "sealed" || programme.Output != recording.Session || programme.AsRunRev != source.AsRunRevision ||
			recording.Revision != source.RecordingRevision || recording.DurationMS != source.Duration {
			return PostSource{}, ErrConflict
		}
		old, err := readPostSource(ctx, tx, source.Production, "", "p.source_digest=?", hash[:])
		if err == nil {
			return old, nil
		}
		if !errors.Is(err, ErrMissing) {
			return PostSource{}, err
		}
		newID := key()
		if _, err := tx.ExecContext(ctx, `INSERT INTO post_sources(id,production_id,recording_id,recording_revision,asrun_revision,
			track,audio_track,duration_ms,source_digest,gaps) VALUES (?,?,?,?,?,?,?,?,?,?)`, newID, source.Production, source.Recording,
			source.RecordingRevision, source.AsRunRevision, source.Track, source.Audio, source.Duration, hash[:], fields); err != nil {
			return PostSource{}, err
		}
		for _, part := range parts {
			if _, err := tx.ExecContext(ctx, `INSERT INTO post_source_parts (source_id,sequence_no,source_epoch,media_ms,duration_ms,blob_key)
				VALUES(?,?,?,?,?,?)`, newID, part.Seq, part.Epoch, part.From, part.Duration, part.Blob.Key); err != nil {
				return PostSource{}, err
			}
		}
		out, err := readPostSource(ctx, tx, source.Production, newID, "1=1")
		if err != nil {
			return out, err
		}
		return out, audit(ctx, tx, recording.Session, "post_source_pinned", actor.Label, out)
	})
}

const postSourceSelect = `SELECT p.id,p.production_id,p.recording_id,p.recording_revision,p.asrun_revision,
	p.track,p.audio_track,p.duration_ms,p.source_digest,p.gaps,p.created_at FROM post_sources p`

func scanPostSource(row scanner) (PostSource, error) {
	var out PostSource
	var sum, fields []byte
	err := row.Scan(&out.ID, &out.Production, &out.Recording, &out.RecordingRevision, &out.AsRunRevision,
		&out.Track, &out.Audio, &out.Duration, &sum, &fields, &out.Created)
	if err != nil {
		return out, missing(err)
	}
	out.Digest = hex.EncodeToString(sum)
	return out, json.Unmarshal(fields, &out.Gaps)
}

func readPostSource(ctx context.Context, db queryer, production, source, filter string, values ...any) (PostSource, error) {
	return scanPostSource(db.QueryRowContext(ctx, postSourceSelect+
		` WHERE p.production_id=? AND (?='' OR p.id=?) AND `+filter+
		` ORDER BY p.created_at DESC,p.id DESC LIMIT 1`, append([]any{production, source, source}, values...)...))
}

func (s *Store) PostSources(ctx context.Context, actor Identity, production string) ([]PostSource, error) {
	if !canPostEdit(actor) {
		return nil, ErrDenied
	}
	if _, err := authorizedProduction(ctx, s.db, actor, production, false, "owner", "editor"); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, postSourceSelect+` WHERE p.production_id=? ORDER BY p.created_at DESC,p.id DESC LIMIT 100`, production)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PostSource{}
	for rows.Next() {
		item, err := scanPostSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func authorizedPostSource(ctx context.Context, db queryer, actor Identity, id string, lock bool) (PostSource, error) {
	if !canPostEdit(actor) {
		return PostSource{}, ErrDenied
	}
	if id == "" {
		return PostSource{}, ErrInvalid
	}
	query := postSourceSelect + " WHERE p.id=?"
	if lock {
		query += " FOR UPDATE"
	}
	value, err := scanPostSource(db.QueryRowContext(ctx, query, id))
	if err != nil {
		return PostSource{}, err
	}
	if _, err := authorizedProduction(ctx, db, actor, value.Production, false, "owner", "editor"); err != nil {
		return PostSource{}, err
	}
	return value, nil
}

func (s *Store) PostSource(ctx context.Context, actor Identity, id string) (PostSource, error) {
	return authorizedPostSource(ctx, s.db, actor, id, false)
}

func (s *Store) PostParts(ctx context.Context, source string, from, to int64) ([]PostPart, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.sequence_no,p.source_epoch,p.media_ms,p.duration_ms,b.blob_key,b.bytes,b.digest
		FROM post_source_parts p JOIN blobs b ON b.blob_key=p.blob_key AND b.state='ready'
		WHERE p.source_id=? AND p.media_ms<? AND p.media_ms+p.duration_ms>? ORDER BY p.media_ms,p.sequence_no`, source, to, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PostPart{}
	for rows.Next() {
		part, err := scanPostPart(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, part)
	}
	return out, rows.Err()
}

func (s *Store) PostPart(ctx context.Context, source string, seq uint64) (PostPart, error) {
	return scanPostPart(s.db.QueryRowContext(ctx, `SELECT p.sequence_no,p.source_epoch,p.media_ms,p.duration_ms,b.blob_key,b.bytes,b.digest
		FROM post_source_parts p JOIN blobs b ON b.blob_key=p.blob_key AND b.state='ready'
		WHERE p.source_id=? AND p.sequence_no=?`, source, seq))
}

func (source PostSource) CheckRange(from, to int64) error {
	if from < 0 || from >= to || to > source.Duration {
		return ErrInvalid
	}
	var gaps []PostGap
	for _, gap := range source.Gaps {
		if gap.From < to && gap.To > from {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) != 0 {
		return &PostGapError{Gaps: gaps}
	}
	return nil
}

func CheckPostCoverage(from, to int64, parts []PostPart) error {
	var gaps []PostGap
	cursor := from
	for _, part := range parts {
		end := part.From + int64(part.Duration)
		if part.From >= to || end <= from {
			continue
		}
		if part.From > cursor {
			gaps = append(gaps, PostGap{cursor, part.From, "missing_fragment"})
		}
		cursor = max(cursor, end)
	}
	if cursor < to {
		gaps = append(gaps, PostGap{cursor, to, "missing_fragment"})
	}
	if len(gaps) != 0 {
		return &PostGapError{Gaps: gaps}
	}
	if len(parts) == 0 {
		return fmt.Errorf("empty coverage: %w", ErrConflict)
	}
	return nil
}
