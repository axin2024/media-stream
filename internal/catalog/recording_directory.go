package catalog

import (
	"context"
	"slices"
	"time"
)

const recordingDirectorySelect = `SELECT COALESCE(r.id,s.id),s.id,s.channel,
	COALESCE(r.state,'capturing'),COALESCE(r.revision,s.revision),COALESCE(r.duration_ms,s.media_duration_ms),
	s.started_at,r.visible_until,c.title
	FROM sessions s JOIN channels c ON c.tenant=s.tenant AND c.channel=s.channel
	LEFT JOIN recordings r ON r.session_id=s.id` + recordingDirectoryScope

const recordingDirectoryScope = ` WHERE s.tenant=? AND (?='' OR s.channel=?) AND (?='' OR s.id=?)
	AND (r.id IS NOT NULL OR (s.next_seq>0 AND s.state<>'archived'))`

func recordingDirectoryArgs(caller Identity) []any {
	return []any{caller.Tenant, caller.Channel, caller.Channel, caller.Session, caller.Session}
}

func maySeeCaptures(caller Identity) bool {
	return slices.Contains([]string{"owner", "director", "editor", "operator"}, caller.Role)
}

func (s *Store) RecordingDirectory(ctx context.Context, caller Identity, before string) ([]Recording, error) {
	if !maySeeCaptures(caller) {
		return s.Recordings(ctx, caller, before)
	}
	query := recordingDirectorySelect
	args := recordingDirectoryArgs(caller)
	if before != "" {
		var started time.Time
		if err := s.db.QueryRowContext(ctx, `SELECT s.started_at FROM sessions s LEFT JOIN recordings r ON r.session_id=s.id`+
			recordingDirectoryScope+` AND COALESCE(r.id,s.id)=?`, append(recordingDirectoryArgs(caller), before)...).Scan(&started); err != nil {
			return nil, missing(err)
		}
		query += ` AND (s.started_at<? OR (s.started_at=? AND COALESCE(r.id,s.id)<?))`
		args = append(args, started, started, before)
	}
	return s.queryRecordings(ctx, query+` ORDER BY s.started_at DESC,COALESCE(r.id,s.id) DESC LIMIT 101`, args...)
}

func (s *Store) RecordingDirectoryEntry(ctx context.Context, caller Identity, id string) (Recording, error) {
	if !maySeeCaptures(caller) {
		return s.Recording(ctx, caller, id)
	}
	row := s.db.QueryRowContext(ctx, recordingDirectorySelect+` AND COALESCE(r.id,s.id)=?`, append(recordingDirectoryArgs(caller), id)...)
	return scanRecording(row)
}
