package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
)

type ProgrammeInput struct {
	Request     string    `json:"request_key"`
	Release     string    `json:"release_id"`
	Title       string    `json:"title"`
	Regions     []string  `json:"regions"`
	From        time.Time `json:"rights_from"`
	Until       time.Time `json:"rights_until"`
	ReplayHours int       `json:"replay_hours"`
}
type Programme struct {
	ProgrammeInput
	ID        string   `json:"id"`
	Channel   string   `json:"channel"`
	Audio     string   `json:"audio_track"`
	Duration  int64    `json:"duration_ms"`
	Languages []string `json:"languages"`
	Revision  uint64   `json:"release_revision"`
}
type LinearPart struct {
	From      int64
	Duration  int
	Blob      Blob
	Generated bool
}

const programmeSelect = `SELECT p.id,p.channel,p.request_key,p.release_id,p.title,p.audio_track,p.duration_ms,p.languages,p.regions,p.rights_from,p.rights_until,p.replay_hours,r.revision
	FROM linear_programmes p JOIN post_releases r ON r.id=p.release_id`

func scanProgramme(row scanner) (Programme, error) {
	var p Programme
	var languages, regions []byte
	err := row.Scan(&p.ID, &p.Channel, &p.Request, &p.Release, &p.Title, &p.Audio, &p.Duration, &languages, &regions, &p.From, &p.Until, &p.ReplayHours, &p.Revision)
	if err != nil {
		return p, missing(err)
	}
	if err = json.Unmarshal(languages, &p.Languages); err != nil {
		return p, err
	}
	return p, json.Unmarshal(regions, &p.Regions)
}
func validRegion(v string) bool {
	return len(v) == 2 && v[0] >= 'A' && v[0] <= 'Z' && v[1] >= 'A' && v[1] <= 'Z'
}
func utcMS(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func channelAccess(ctx context.Context, db queryer, actor Identity, ch string, lock bool, roles ...string) error {
	if !actor.Allows(actor.Tenant, ch, "", roles...) {
		return ErrDenied
	}
	query := "SELECT 1 FROM channels WHERE tenant=? AND channel=?"
	if lock {
		query += " FOR UPDATE"
	}
	var found int
	return missing(db.QueryRowContext(ctx, query, actor.Tenant, ch).Scan(&found))
}
func approvedMaterial(ctx context.Context, db queryer, actor Identity, ch, id string, lock bool) (PostSource, PostJob, error) {
	var src PostSource
	var job PostJob
	q := postReleaseSelect + " WHERE id=? AND state='published'"
	if lock {
		q += " FOR UPDATE"
	}
	r, err := scanPostRelease(db.QueryRowContext(ctx, q, id))
	if err != nil {
		return src, job, err
	}
	p, err := readProduction(ctx, db, r.Production, false)
	if err != nil {
		return src, job, err
	}
	if p.Channel != ch || !actor.Allows(p.Tenant, ch, p.Output, "editor", "owner") {
		return src, job, ErrDenied
	}
	src, err = readPostSource(ctx, db, p.ID, r.Source, "1=1")
	if err != nil {
		return src, job, err
	}
	job, err = readPostJob(ctx, db, src.ID, r.Job, false)
	if err != nil {
		return src, job, err
	}
	if job.State != "ready" || (job.Kind != "replay" && job.Kind != "clip") {
		return src, job, ErrConflict
	}
	if job.Kind == "replay" {
		_, err = readRecording(ctx, db, src.Recording, actor, true, false)
	}
	return src, job, err
}
func (s *Store) LinearMaterial(ctx context.Context, actor Identity, ch, release string) (PostSource, PostJob, error) {
	return approvedMaterial(ctx, s.db, actor, ch, release, false)
}
func (s *Store) RegisterProgramme(ctx context.Context, actor Identity, ch string, in ProgrammeInput, parts []LinearPart, tracks []string) (Programme, error) {
	if !requestKey.MatchString(in.Request) || !strictText(in.Title, 160) || len(in.Regions) == 0 || len(in.Regions) > 250 || in.ReplayHours < 0 || in.ReplayHours > 8760 || len(parts) == 0 {
		return Programme{}, ErrInvalid
	}
	in.From, in.Until = utcMS(in.From), utcMS(in.Until)
	if in.From.Year() < 2000 || in.Until.Year() > 2099 || !in.From.Before(in.Until) {
		return Programme{}, ErrInvalid
	}
	in.Regions = slices.Clone(in.Regions)
	slices.Sort(in.Regions)
	in.Regions = slices.Compact(in.Regions)
	for _, v := range in.Regions {
		if !validRegion(v) && !(v == "*" && len(in.Regions) == 1) {
			return Programme{}, ErrInvalid
		}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return Programme{}, err
	}
	digest := sha256.Sum256(raw)
	return transaction(ctx, s, func(tx *sql.Tx) (Programme, error) {
		if err := channelAccess(ctx, tx, actor, ch, true, "editor", "owner"); err != nil {
			return Programme{}, err
		}
		var id string
		var old []byte
		err := tx.QueryRowContext(ctx, "SELECT id,spec_digest FROM linear_programmes WHERE tenant=? AND channel=? AND request_key=?", actor.Tenant, ch, in.Request).Scan(&id, &old)
		if err == nil {
			if !bytes.Equal(old, digest[:]) {
				return Programme{}, ErrConflict
			}
			return scanProgramme(tx.QueryRowContext(ctx, programmeSelect+" WHERE p.id=?", id))
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Programme{}, err
		}
		src, job, err := approvedMaterial(ctx, tx, actor, ch, in.Release, true)
		if err != nil {
			return Programme{}, err
		}
		var total int64
		for _, part := range parts {
			if part.From != total || part.Duration < 1 || part.Blob.Key == "" {
				return Programme{}, ErrInvalid
			}
			total += int64(part.Duration)
		}
		if total != job.To-job.From {
			return Programme{}, ErrInvalid
		}
		slices.Sort(tracks)
		lang, err := json.Marshal(tracks)
		if err != nil {
			return Programme{}, err
		}
		regions, err := json.Marshal(in.Regions)
		if err != nil {
			return Programme{}, err
		}
		id = key()
		_, err = tx.ExecContext(ctx, `INSERT INTO linear_programmes(id,tenant,channel,release_id,title,audio_track,duration_ms,languages,regions,rights_from,rights_until,replay_hours,request_key,spec_digest)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, actor.Tenant, ch, in.Release, in.Title, src.Audio, total, lang, regions, in.From, in.Until, in.ReplayHours, in.Request, digest[:])
		if err != nil {
			return Programme{}, err
		}
		for _, part := range parts {
			if part.Generated {
				if err = registerBlob(ctx, tx, part.Blob); err != nil {
					return Programme{}, err
				}
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO linear_parts(programme_id,pos_ms,duration_ms,blob_key) VALUES(?,?,?,?)", id, part.From, part.Duration, part.Blob.Key); err != nil {
				return Programme{}, err
			}
		}
		return scanProgramme(tx.QueryRowContext(ctx, programmeSelect+" WHERE p.id=?", id))
	})
}
func (s *Store) Programmes(ctx context.Context, actor Identity, ch string) ([]Programme, error) {
	if err := channelAccess(ctx, s.db, actor, ch, false, "owner", "editor", "director", "operator"); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, programmeSelect+" WHERE p.tenant=? AND p.channel=? ORDER BY p.title,r.revision DESC,p.id", actor.Tenant, ch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Programme{}
	for rows.Next() {
		p, err := scanProgramme(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (s *Store) SetViewerRegion(ctx context.Context, actor Identity, viewer, region string) error {
	region = strings.ToUpper(region)
	if actor.Role != "owner" || actor.Channel != "" || actor.Session != "" {
		return ErrDenied
	}
	if !strictText(viewer, 96) || !validRegion(region) {
		return ErrInvalid
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM credentials WHERE tenant=? AND label=? AND revoked_at IS NULL AND expires_at>UTC_TIMESTAMP(6))", actor.Tenant, viewer).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrMissing
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO linear_viewer_regions(tenant,viewer,region) VALUES(?,?,?) AS new ON DUPLICATE KEY UPDATE region=new.region", actor.Tenant, viewer, region)
	return err
}
