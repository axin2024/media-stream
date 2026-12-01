package catalog

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type PostReleaseInput struct {
	Job     string `json:"job_id"`
	Edition string `json:"edition"`
	Scope   string `json:"scope"`
}

type PostRelease struct {
	PostReleaseInput
	ID          string     `json:"id"`
	Source      string     `json:"source_id"`
	Production  string     `json:"production_id"`
	Revision    uint64     `json:"revision"`
	State       string     `json:"state"`
	RequestedBy string     `json:"requested_by"`
	ReviewedBy  string     `json:"reviewed_by,omitempty"`
	Published   *time.Time `json:"published_at,omitempty"`
	Withdrawn   *time.Time `json:"withdrawn_at,omitempty"`
}

const postReleaseSelect = `SELECT id,source_id,production_id,edition,revision,job_id,scope,state,requested_by,
	COALESCE(reviewed_by,''),published_at,withdrawn_at FROM post_releases`

func scanPostRelease(row scanner) (PostRelease, error) {
	var release PostRelease
	err := row.Scan(&release.ID, &release.Source, &release.Production, &release.Edition, &release.Revision,
		&release.Job, &release.Scope, &release.State, &release.RequestedBy, &release.ReviewedBy,
		&release.Published, &release.Withdrawn)
	return release, missing(err)
}

func (s *Store) PostReleases(ctx context.Context, actor Identity, source string) ([]PostRelease, error) {
	if _, err := authorizedPostSource(ctx, s.db, actor, source, false); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, postReleaseSelect+" WHERE source_id=? ORDER BY created_at DESC,id DESC LIMIT 100", source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PostRelease{}
	for rows.Next() {
		release, err := scanPostRelease(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, release)
	}
	return result, rows.Err()
}

func (s *Store) CreatePostRelease(ctx context.Context, actor Identity, source string, input PostReleaseInput) (PostRelease, error) {
	if !identifier.MatchString(input.Edition) || (input.Scope != "public" && input.Scope != "restricted") {
		return PostRelease{}, ErrInvalid
	}
	return transaction(ctx, s, func(tx *sql.Tx) (PostRelease, error) {
		src, err := authorizedPostSource(ctx, tx, actor, source, false)
		if err != nil {
			return PostRelease{}, err
		}
		if _, err := authorizedProduction(ctx, tx, actor, src.Production, true, "owner", "editor"); err != nil {
			return PostRelease{}, err
		}
		job, err := readPostJob(ctx, tx, source, input.Job, false)
		if err != nil {
			return PostRelease{}, err
		}
		if job.State != "ready" || job.Kind == "transcribe" {
			return PostRelease{}, ErrConflict
		}
		latest, err := scanPostRelease(tx.QueryRowContext(ctx, postReleaseSelect+
			" WHERE production_id=? AND edition=? ORDER BY revision DESC LIMIT 1 FOR UPDATE", src.Production, input.Edition))
		if err != nil && !errors.Is(err, ErrMissing) {
			return PostRelease{}, err
		}
		if latest.Source == source && latest.PostReleaseInput == input && (latest.State == "review" || latest.State == "published") {
			return latest, nil
		}
		id := key()
		_, err = tx.ExecContext(ctx, `INSERT INTO post_releases
			(id,source_id,production_id,edition,revision,job_id,scope,requested_by) VALUES(?,?,?,?,?,?,?,?)`,
			id, source, src.Production, input.Edition, latest.Revision+1, input.Job, input.Scope, actor.Label)
		if err != nil {
			return PostRelease{}, err
		}
		result, err := scanPostRelease(tx.QueryRowContext(ctx, postReleaseSelect+" WHERE id=?", id))
		if err != nil {
			return result, err
		}
		return result, audit(ctx, tx, src.Recording, "post_release_requested", actor.Label, result)
	})
}

func (s *Store) PostRelease(ctx context.Context, actor Identity, source, id string) (PostRelease, error) {
	if _, err := authorizedPostSource(ctx, s.db, actor, source, false); err != nil {
		return PostRelease{}, err
	}
	return scanPostRelease(s.db.QueryRowContext(ctx, postReleaseSelect+" WHERE id=? AND source_id=?", id, source))
}

func (s *Store) ReviewPostRelease(ctx context.Context, actor Identity, source, id, action string, revision uint64) (PostRelease, error) {
	if actor.Role != "owner" {
		return PostRelease{}, ErrDenied
	}
	return transaction(ctx, s, func(tx *sql.Tx) (PostRelease, error) {
		src, err := authorizedPostSource(ctx, tx, actor, source, false)
		if err != nil {
			return PostRelease{}, err
		}
		if _, err := authorizedProduction(ctx, tx, actor, src.Production, true, "owner"); err != nil {
			return PostRelease{}, err
		}
		release, err := scanPostRelease(tx.QueryRowContext(ctx, postReleaseSelect+
			" WHERE id=? AND source_id=? FOR UPDATE", id, source))
		if err != nil {
			return release, err
		}
		if release.Revision != revision {
			return release, ErrConflict
		}
		switch action {
		case "publish":
			if release.State == "published" {
				return release, nil
			}
			if release.State != "review" {
				return release, ErrConflict
			}
			job, err := readPostJob(ctx, tx, source, release.Job, true)
			if err != nil {
				return release, err
			}
			if job.State != "ready" {
				return release, ErrConflict
			}
			if job.Kind == "replay" {
				if _, err := readRecording(ctx, tx, src.Recording, actor, true, true); err != nil {
					return release, err
				}
			}
			var newer bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM post_releases WHERE production_id=?
				AND edition=? AND revision>? AND published_at IS NOT NULL)`, src.Production, release.Edition, revision).Scan(&newer); err != nil {
				return release, err
			}
			if newer {
				return release, ErrConflict
			}
			_, err = tx.ExecContext(ctx, `UPDATE post_releases SET state='superseded'
				WHERE production_id=? AND edition=? AND state='published'`, src.Production, release.Edition)
			if err != nil {
				return release, err
			}
			_, err = tx.ExecContext(ctx, "UPDATE post_releases SET state='published',reviewed_by=?,published_at=UTC_TIMESTAMP(6) WHERE id=?",
				actor.Label, id)
			if err != nil {
				return release, err
			}
		case "withdraw":
			if release.State == "withdrawn" {
				return release, nil
			}
			if release.State != "published" && release.State != "superseded" && release.State != "review" {
				return release, ErrConflict
			}
			if _, err := tx.ExecContext(ctx, "UPDATE post_releases SET state='withdrawn',withdrawn_at=UTC_TIMESTAMP(6) WHERE id=?", id); err != nil {
				return release, err
			}
		default:
			return release, ErrInvalid
		}
		result, err := scanPostRelease(tx.QueryRowContext(ctx, postReleaseSelect+" WHERE id=?", id))
		if err != nil {
			return result, err
		}
		return result, audit(ctx, tx, src.Recording, "post_release_"+action, actor.Label, result)
	})
}

func (s *Store) PublishedPostMedia(ctx context.Context, actor Identity, id string) (PostSource, PostJob, string, error) {
	release, err := scanPostRelease(s.db.QueryRowContext(ctx, postReleaseSelect+" WHERE id=? AND state='published'", id))
	if err != nil {
		return PostSource{}, PostJob{}, "", err
	}
	p, err := readProduction(ctx, s.db, release.Production, false)
	if err != nil {
		return PostSource{}, PostJob{}, "", err
	}
	if release.Scope == "restricted" && !actor.Allows(p.Tenant, p.Channel, p.Output, "owner", "editor", "operator", "director", "viewer") {
		return PostSource{}, PostJob{}, "", ErrDenied
	}
	source, err := readPostSource(ctx, s.db, p.ID, release.Source, "1=1")
	if err != nil {
		return source, PostJob{}, "", err
	}
	job, err := readPostJob(ctx, s.db, release.Source, release.Job, false)
	if err != nil {
		return source, job, "", err
	}
	if job.State != "ready" || job.Kind == "transcribe" {
		return source, job, "", ErrMissing
	}
	if job.Kind == "replay" {
		if _, err := readRecording(ctx, s.db, source.Recording, Identity{Tenant: p.Tenant}, true, false); err != nil {
			return source, job, "", err
		}
	}
	return source, job, p.Title, nil
}
