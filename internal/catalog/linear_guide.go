package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type GuideEntry struct {
	Schedule  string    `json:"schedule"`
	Slot      int       `json:"slot"`
	Programme string    `json:"programme"`
	Title     string    `json:"title"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	State     string    `json:"state"`
	Reserved  bool      `json:"reserved"`
	Local     string    `json:"local_time"`
	Zone      string    `json:"channel_time_zone"`
}

const viewerRegion = `('*' MEMBER OF(p.regions) OR EXISTS(SELECT 1 FROM linear_viewer_regions vr WHERE vr.tenant=p.tenant AND vr.viewer=? AND vr.region MEMBER OF(p.regions)))`

func (s *Store) LinearGuide(ctx context.Context, actor Identity, ch, zone string, now time.Time) ([]GuideEntry, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		return nil, ErrInvalid
	}
	if err := channelAccess(ctx, s.db, actor, ch, false, "owner", "editor", "operator", "director", "viewer"); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,s.ordinal,p.id,p.title,s.starts,TIMESTAMPADD(MICROSECOND,p.duration_ms*1000,s.starts),c.status,c.zone,
		EXISTS(SELECT 1 FROM linear_reminders v WHERE v.schedule_id=c.id AND v.ordinal=s.ordinal AND v.viewer=?),
		EXISTS(SELECT 1 FROM linear_asrun a WHERE a.schedule_id=c.id AND a.slot_index=s.ordinal AND a.programme_id=p.id AND a.starts<=? AND TIMESTAMPADD(MICROSECOND,a.duration_ms*1000,a.starts)>?),
		EXISTS(SELECT 1 FROM linear_asrun a WHERE a.schedule_id=c.id AND a.programme_id=p.id AND a.slot_index=s.ordinal AND a.starts<=? AND TIMESTAMPADD(HOUR,p.replay_hours,TIMESTAMPADD(MICROSECOND,a.duration_ms*1000,a.starts))>?)
		FROM linear_slots s JOIN linear_schedules c ON c.id=s.schedule_id JOIN linear_programmes p ON p.id=s.programme_id JOIN post_releases r ON r.id=p.release_id
		WHERE c.tenant=? AND c.channel=? AND c.status<>'draft' AND r.state IN ('published','superseded') AND p.rights_until>? AND `+viewerRegion+` ORDER BY s.starts,c.id,s.ordinal LIMIT 512`, actor.Label, now, now, now, now, actor.Tenant, ch, now, actor.Label)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GuideEntry{}
	for rows.Next() {
		var v GuideEntry
		var state string
		var current, replay bool
		if err = rows.Scan(&v.Schedule, &v.Slot, &v.Programme, &v.Title, &v.Start, &v.End, &state, &v.Zone, &v.Reserved, &current, &replay); err != nil {
			return nil, err
		}
		switch {
		case current:
			v.State = "now"
		case v.Start.After(now):
			v.State = "next"
		case replay:
			v.State = "catchup"
		case state == "finished":
			continue
		default:
			v.State = "scheduled"
		}
		v.Local = v.Start.In(loc).Format(time.RFC3339)
		out = append(out, v)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	actual, err := s.db.QueryContext(ctx, `SELECT c.id,a.slot_index,p.id,p.title,a.starts,TIMESTAMPADD(MICROSECOND,a.duration_ms*1000,a.starts),c.zone
		FROM linear_asrun a JOIN linear_schedules c ON c.id=a.schedule_id JOIN linear_programmes p ON p.id=a.programme_id JOIN post_releases r ON r.id=p.release_id
		WHERE c.tenant=? AND c.channel=? AND a.kind IN ('filler','interrupt') AND a.starts<=? AND TIMESTAMPADD(MICROSECOND,a.duration_ms*1000,a.starts)>?
		AND p.rights_from<=? AND p.rights_until>? AND r.state IN ('published','superseded') AND `+viewerRegion, actor.Tenant, ch, now, now, now, now, actor.Label)
	if err != nil {
		return nil, err
	}
	defer actual.Close()
	for actual.Next() {
		var v GuideEntry
		if err = actual.Scan(&v.Schedule, &v.Slot, &v.Programme, &v.Title, &v.Start, &v.End, &v.Zone); err != nil {
			return nil, err
		}
		v.State = "now"
		v.Local = v.Start.In(loc).Format(time.RFC3339)
		out = append([]GuideEntry{v}, out...)
	}
	return out, actual.Err()
}
func (s *Store) ReserveLinear(ctx context.Context, actor Identity, id string, slot int) error {
	if slot < 0 {
		return ErrInvalid
	}
	returnErr := func(tx *sql.Tx) (bool, error) {
		c, err := loadCalendar(ctx, tx, actor.Tenant, id, true)
		if err != nil {
			return false, err
		}
		if err = channelAccess(ctx, tx, actor, c.Channel, false, "owner", "editor", "operator", "director", "viewer"); err != nil {
			return false, err
		}
		if slot >= len(c.Slots) || c.Status == "draft" || c.Status == "finished" {
			return false, ErrConflict
		}
		var allowed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM linear_programmes p JOIN post_releases r ON r.id=p.release_id WHERE p.id=? AND r.state IN ('published','superseded') AND p.rights_until>UTC_TIMESTAMP(6) AND `+viewerRegion+`)`, c.Slots[slot].Programme, actor.Label).Scan(&allowed)
		if err != nil {
			return false, err
		}
		if !allowed {
			return false, ErrDenied
		}
		_, err = tx.ExecContext(ctx, "INSERT IGNORE INTO linear_reminders(schedule_id,ordinal,viewer) VALUES(?,?,?)", id, slot, actor.Label)
		return true, err
	}
	_, err := transaction(ctx, s, returnErr)
	return err
}

type AirSegment struct {
	Sequence  int       `json:"sequence"`
	Slot      int       `json:"slot"`
	Programme string    `json:"programme"`
	Release   string    `json:"release"`
	Revision  uint64    `json:"release_revision"`
	Title     string    `json:"title"`
	Job       string    `json:"-"`
	Source    int64     `json:"source_ms"`
	Duration  int       `json:"duration_ms"`
	Kind      string    `json:"kind"`
	Start     time.Time `json:"start"`
	Emitted   time.Time `json:"emitted"`
	Node      string    `json:"node"`
	Languages []string  `json:"languages"`
	Blob      Blob      `json:"-"`
}

const airSelect = `SELECT a.sequence_no,a.slot_index,p.id,p.release_id,r.revision,p.title,r.job_id,a.source_ms,a.duration_ms,a.kind,a.starts,a.emitted,a.node,p.languages,b.blob_key,b.bytes,b.digest
	FROM linear_asrun a JOIN linear_schedules c ON c.id=a.schedule_id JOIN linear_programmes p ON p.id=a.programme_id JOIN post_releases r ON r.id=p.release_id
	JOIN linear_parts f ON f.programme_id=a.programme_id AND f.pos_ms=a.source_ms JOIN blobs b ON b.blob_key=f.blob_key
	JOIN post_sources src ON src.id=r.source_id JOIN post_jobs j ON j.id=r.job_id JOIN recordings rec ON rec.id=src.recording_id`

func readAir(rows *sql.Rows) ([]AirSegment, error) {
	defer rows.Close()
	items := []AirSegment{}
	for rows.Next() {
		var v AirSegment
		var languages, digest []byte
		if err := rows.Scan(&v.Sequence, &v.Slot, &v.Programme, &v.Release, &v.Revision, &v.Title, &v.Job, &v.Source, &v.Duration, &v.Kind, &v.Start, &v.Emitted, &v.Node, &languages, &v.Blob.Key, &v.Blob.Bytes, &digest); err != nil {
			return nil, err
		}
		copy(v.Blob.Digest[:], digest)
		if err := json.Unmarshal(languages, &v.Languages); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}
func (s *Store) LinearMedia(ctx context.Context, actor Identity, id string, seq int, now time.Time) ([]AirSegment, bool, error) {
	var ch, status string
	err := s.db.QueryRowContext(ctx, "SELECT channel,status FROM linear_schedules WHERE tenant=? AND id=? AND status IN ('playing','finished')", actor.Tenant, id).Scan(&ch, &status)
	if err != nil {
		return nil, false, missing(err)
	}
	if err := channelAccess(ctx, s.db, actor, ch, false, "owner", "editor", "operator", "director", "viewer"); err != nil {
		return nil, false, err
	}
	q := airSelect + ` WHERE c.id=? AND c.tenant=? AND r.state IN ('published','superseded') AND b.state='ready' AND p.rights_from<=? AND p.rights_until>? AND a.starts<=?
		AND (JSON_UNQUOTE(JSON_EXTRACT(j.spec,'$.kind'))<>'replay' OR rec.state='published') AND ` + viewerRegion + `
		AND ((c.status='playing' AND TIMESTAMPADD(SECOND,30,TIMESTAMPADD(MICROSECOND,a.duration_ms*1000,a.starts))>?)
		OR (p.replay_hours>0 AND TIMESTAMPADD(HOUR,p.replay_hours,TIMESTAMPADD(MICROSECOND,a.duration_ms*1000,a.starts))>?))`
	args := []any{id, actor.Tenant, now, now, now, actor.Label, now, now}
	if seq > 0 {
		q += " AND a.sequence_no=?"
		args = append(args, seq)
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY a.sequence_no", args...)
	if err != nil {
		return nil, false, err
	}
	items, err := readAir(rows)
	if err == nil && len(items) == 0 {
		return nil, false, ErrDenied
	}
	return items, status == "finished", err
}

type Makeup struct {
	Slot   int    `json:"slot"`
	Future string `json:"future_schedule,omitempty"`
}
type AirReport struct {
	Calendar LinearCalendar `json:"calendar"`
	Segments []AirSegment   `json:"actual"`
	Makeups  []Makeup       `json:"makeups"`
}

func (s *Store) AirReport(ctx context.Context, actor Identity, ch, id string) (AirReport, error) {
	var out AirReport
	if err := channelAccess(ctx, s.db, actor, ch, false, "owner", "editor", "director", "operator"); err != nil {
		return out, err
	}
	c, err := loadCalendar(ctx, s.db, actor.Tenant, id, false)
	if err != nil {
		return out, err
	}
	if c.Channel != ch {
		return out, ErrDenied
	}
	c.Issues, err = calendarIssues(ctx, s.db, actor.Tenant, c)
	if err != nil {
		return out, err
	}
	out.Calendar = c
	rows, err := s.db.QueryContext(ctx, airSelect+" WHERE c.id=? ORDER BY a.sequence_no", id)
	if err != nil {
		return out, err
	}
	out.Segments, err = readAir(rows)
	if err != nil {
		return out, err
	}
	rows, err = s.db.QueryContext(ctx, "SELECT ordinal,COALESCE(future_schedule,'') FROM linear_makeups WHERE schedule_id=? ORDER BY ordinal", id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out.Makeups = []Makeup{}
	for rows.Next() {
		var m Makeup
		if err = rows.Scan(&m.Slot, &m.Future); err != nil {
			return out, err
		}
		out.Makeups = append(out.Makeups, m)
	}
	return out, rows.Err()
}
func (s *Store) ScheduleMakeup(ctx context.Context, actor Identity, ch, id string, ordinal int, at time.Time) (string, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (string, error) {
		if err := channelAccess(ctx, tx, actor, ch, true, "owner", "editor", "director"); err != nil {
			return "", err
		}
		c, err := loadCalendar(ctx, tx, actor.Tenant, id, true)
		if err != nil {
			return "", err
		}
		if ch != c.Channel {
			return "", ErrDenied
		}
		if ordinal < 0 || ordinal >= len(c.Slots) {
			return "", ErrInvalid
		}
		var previous string
		err = tx.QueryRowContext(ctx, "SELECT COALESCE(future_schedule,'') FROM linear_makeups WHERE schedule_id=? AND ordinal=? FOR UPDATE", id, ordinal).Scan(&previous)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrMissing
		}
		if err != nil {
			return "", err
		}
		if previous != "" {
			return previous, nil
		}
		at = utcMS(at)
		if !at.After(time.Now()) || at.Year() > 2099 {
			return "", ErrInvalid
		}
		slot := c.Slots[ordinal]
		end := at.Add(time.Duration(slot.Duration) * time.Millisecond)
		newID := key()
		_, err = tx.ExecContext(ctx, `INSERT INTO linear_schedules(id,tenant,channel,zone,starts,ends,filler,request_key,spec_digest,created_by) VALUES(?,?,?,?,?,?,NULLIF(?,''),?,UNHEX(SHA2(?,256)),?)`, newID, actor.Tenant, ch, c.Zone, at, end, c.Filler, newID, newID, actor.Label)
		if err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO linear_slots(schedule_id,ordinal,programme_id,starts,source_slot) VALUES(?,0,?,?,?)", newID, slot.Programme, at, id)
		if err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, "UPDATE linear_makeups SET future_schedule=? WHERE schedule_id=? AND ordinal=?", newID, id, ordinal)
		return newID, err
	})
}
