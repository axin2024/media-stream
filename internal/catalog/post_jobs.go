package catalog

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

type PostJobSpec struct {
	Kind     string   `json:"kind"`
	From     int64    `json:"from_ms"`
	To       int64    `json:"to_ms"`
	Captions []string `json:"transcripts,omitempty"`
	Language string   `json:"language,omitempty"`
	Model    string   `json:"model_version,omitempty"`
	Expected uint64   `json:"expected_revision,omitempty"`
	Encoding string   `json:"encoding,omitempty"`
}

type PostJob struct {
	ID     string `json:"id"`
	Source string `json:"source_id"`
	PostJobSpec
	State       string         `json:"state"`
	Attempt     int            `json:"attempts"`
	Failure     string         `json:"failure,omitempty"`
	Transcript  string         `json:"transcript_id,omitempty"`
	RequestedBy string         `json:"requested_by"`
	Created     time.Time      `json:"created_at"`
	Artifacts   []PostArtifact `json:"artifacts,omitempty"`
	Node        string         `json:"-"`
}

type PostArtifact struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	Digest string `json:"sha256"`
	Blob   Blob   `json:"-"`
}

const postJobSelect = `SELECT id,source_id,spec,state,attempts,failure,COALESCE(transcript_id,''),
	requested_by,created_at,COALESCE(owner_node,'') FROM post_jobs`

func scanPostJob(row scanner) (PostJob, error) {
	var job PostJob
	var spec []byte
	err := row.Scan(&job.ID, &job.Source, &spec, &job.State, &job.Attempt, &job.Failure, &job.Transcript, &job.RequestedBy, &job.Created, &job.Node)
	if err != nil {
		return job, missing(err)
	}
	return job, json.Unmarshal(spec, &job.PostJobSpec)
}

func readPostJob(ctx context.Context, db queryer, source, id string, lock bool) (PostJob, error) {
	query := postJobSelect + " WHERE source_id=? AND id=?"
	if lock {
		query += " FOR UPDATE"
	}
	return scanPostJob(db.QueryRowContext(ctx, query, source, id))
}

func validatePostJob(ctx context.Context, tx *sql.Tx, src PostSource, input *PostJobSpec) error {
	if input.From%ProductionFrameMS != 0 || input.To%ProductionFrameMS != 0 {
		return ErrInvalid
	}
	switch input.Kind {
	case "transcribe":
		if !languageTag.MatchString(input.Language) || !requestKey.MatchString(input.Model) || len(input.Captions) != 0 ||
			input.Encoding != "" || input.To-input.From > 1800000 {
			return ErrInvalid
		}
		input.Language = strings.ToLower(input.Language)
	case "clip", "replay":
		if input.Language != "" || input.Model != "" || input.Expected != 0 || len(input.Captions) > 16 {
			return ErrInvalid
		}
		if input.Kind == "clip" {
			if !ValidEditRange(input.From, input.To) {
				return ErrInvalid
			}
			if input.Encoding == "" {
				input.Encoding = "avc-aac-720p-v1"
			}
			if input.Encoding != "avc-aac-720p-v1" {
				return ErrInvalid
			}
		} else {
			if input.From != 0 || input.To != src.Duration {
				return ErrInvalid
			}
			if input.Encoding == "" {
				input.Encoding = "original-hls-v1"
			}
			if input.Encoding != "original-hls-v1" {
				return ErrInvalid
			}
		}
		slices.Sort(input.Captions)
		languages := map[string]bool{}
		for _, id := range input.Captions {
			caption, err := readPostTranscript(ctx, tx, src.ID, id)
			if err != nil {
				return err
			}
			if len(caption.Review) != 0 || languages[caption.Language] {
				return &ProductionInputError{Field: "transcripts", Cause: "select one checked subtitle version per language"}
			}
			languages[caption.Language] = true
		}
	default:
		return ErrInvalid
	}
	return src.CheckRange(input.From, input.To)
}

func (s *Store) QueuePostJob(ctx context.Context, actor Identity, source string, input PostJobSpec) (PostJob, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (PostJob, error) {
		src, err := authorizedPostSource(ctx, tx, actor, source, true)
		if err != nil {
			return PostJob{}, err
		}
		if err := validatePostJob(ctx, tx, src, &input); err != nil {
			return PostJob{}, err
		}
		sum := digest(input)
		prior, err := scanPostJob(tx.QueryRowContext(ctx, postJobSelect+" WHERE source_id=? AND kind=? AND fingerprint=?", source, input.Kind, sum[:]))
		if err == nil {
			return prior, nil
		}
		if !errors.Is(err, ErrMissing) {
			return prior, err
		}
		if input.Kind == "transcribe" {
			last, err := latestPostTranscript(ctx, tx, src.ID, input.Language)
			if err != nil && !errors.Is(err, ErrMissing) {
				return PostJob{}, err
			}
			if last.Revision != input.Expected {
				return PostJob{}, ErrConflict
			}
		}
		body, err := json.Marshal(input)
		if err != nil {
			return PostJob{}, err
		}
		id := key()
		if _, err := tx.ExecContext(ctx, `INSERT INTO post_jobs(id,source_id,kind,fingerprint,spec,requested_by)
			VALUES(?,?,?,?,?,?)`, id, source, input.Kind, sum[:], body, actor.Label); err != nil {
			return PostJob{}, err
		}
		job, err := readPostJob(ctx, tx, source, id, false)
		if err != nil {
			return job, err
		}
		return job, audit(ctx, tx, src.Recording, "post_job_queued", actor.Label, job)
	})
}

func (s *Store) RetryPostJob(ctx context.Context, actor Identity, src, id string) (PostJob, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (PostJob, error) {
		if _, err := authorizedPostSource(ctx, tx, actor, src, true); err != nil {
			return PostJob{}, err
		}
		job, err := readPostJob(ctx, tx, src, id, true)
		if err != nil || job.State == "queued" || job.State == "running" || job.State == "ready" {
			return job, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE post_jobs SET state='queued',failure='',owner_node=NULL,lease_until=NULL WHERE id=?", id)
		if err != nil {
			return job, err
		}
		job.State, job.Failure = "queued", ""
		return job, nil
	})
}

func (s *Store) PostJobs(ctx context.Context, actor Identity, source string) ([]PostJob, error) {
	if _, err := authorizedPostSource(ctx, s.db, actor, source, false); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, postJobSelect+" WHERE source_id=? ORDER BY created_at DESC,id DESC LIMIT 100", source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PostJob{}
	for rows.Next() {
		job, err := scanPostJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func (s *Store) PostJob(ctx context.Context, actor Identity, source, id string) (PostJob, error) {
	if _, err := authorizedPostSource(ctx, s.db, actor, source, false); err != nil {
		return PostJob{}, err
	}
	job, err := readPostJob(ctx, s.db, source, id, false)
	if err != nil || job.State != "ready" {
		return job, err
	}
	job.Artifacts, err = s.PostArtifacts(ctx, id)
	return job, err
}

func (s *Store) ClaimPostJob(ctx context.Context, node string) (*PostJob, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (*PostJob, error) {
		capacity, err := nodeCapacity(ctx, tx, node)
		if err != nil || !capacity {
			return nil, err
		}
		job, err := scanPostJob(tx.QueryRowContext(ctx, postJobSelect+` WHERE state='queued' OR
			(state='running' AND lease_until<=UTC_TIMESTAMP(6)) ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`))
		if errors.Is(err, ErrMissing) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		job.Attempt++
		job.Node, job.State = node, "running"
		_, err = tx.ExecContext(ctx, `UPDATE post_jobs SET attempts=?,owner_node=?,state='running',failure='',
			lease_until=TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(6)) WHERE id=?`, job.Attempt, node, leaseSeconds, job.ID)
		return &job, err
	})
}

func (s *Store) RenewPostJob(ctx context.Context, job PostJob) error {
	result, err := s.db.ExecContext(ctx, `UPDATE post_jobs SET lease_until=TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(6))
		WHERE id=? AND owner_node=? AND attempts=? AND state='running' AND lease_until>UTC_TIMESTAMP(6)`, leaseSeconds, job.ID, job.Node, job.Attempt)
	return fencedResult(result, err)
}

func (s *Store) PostJobInputs(ctx context.Context, job PostJob) (PostSource, []PostTranscript, error) {
	source, err := scanPostSource(s.db.QueryRowContext(ctx, postSourceSelect+" WHERE p.id=?", job.Source))
	if err != nil {
		return source, nil, err
	}
	items := make([]PostTranscript, 0, len(job.Captions))
	for _, id := range job.Captions {
		value, err := readPostTranscript(ctx, s.db, source.ID, id)
		if err != nil {
			return source, nil, err
		}
		items = append(items, value)
	}
	return source, items, nil
}

type PostOutcome struct {
	Transcript *PostTranscriptInput
	Notes      []PostGap
	Artifacts  map[string]Blob
	Failure    string
}

func (s *Store) FinishPostJob(ctx context.Context, job PostJob, out PostOutcome) error {
	_, err := transaction(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var zero struct{}
		source, err := scanPostSource(tx.QueryRowContext(ctx, postSourceSelect+" WHERE p.id=? FOR UPDATE", job.Source))
		if err != nil {
			return zero, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE post_jobs SET state='failed',failure='incomplete'
			WHERE id=? AND owner_node=? AND attempts=? AND state='running' AND lease_until>UTC_TIMESTAMP(6)`, job.ID, job.Node, job.Attempt)
		if err := fencedResult(result, err); err != nil {
			return zero, err
		}
		transcript := ""
		var validation error
		if out.Failure == "" {
			if job.Kind == "transcribe" {
				if out.Transcript == nil {
					return zero, ErrInvalid
				}
				out.Transcript.Language, out.Transcript.Expected = job.Language, job.Expected
				validation = validatePostTranscriptRange(source, out.Transcript.Cues)
				if validation == nil {
					value, saveErr := savePostTranscript(ctx, tx, source, "processor", job.Model, job.RequestedBy, *out.Transcript, out.Notes)
					validation, transcript = saveErr, value.ID
				}
			} else {
				validation = registerPostArtifacts(ctx, tx, job, out.Artifacts)
			}
		}
		if validation != nil {
			var invalid *ProductionInputError
			var gap *PostGapError
			switch {
			case errors.Is(validation, ErrConflict):
				out.Failure = "transcript_revision_changed"
			case errors.Is(validation, ErrInvalid), errors.As(validation, &invalid), errors.As(validation, &gap):
				out.Failure = "invalid_output"
			default:
				return zero, validation
			}
		}
		state := "ready"
		if out.Failure != "" {
			state = "failed"
		}
		_, err = tx.ExecContext(ctx, `UPDATE post_jobs SET state=?,failure=?,transcript_id=NULLIF(?,''),lease_until=NULL,owner_node=NULL WHERE id=?`,
			state, shortDiagnostic(out.Failure), transcript, job.ID)
		if err != nil {
			return zero, err
		}
		return zero, audit(ctx, tx, source.Recording, "post_job_result", job.Node, map[string]any{"job_id": job.ID, "attempt": job.Attempt, "state": state, "failure": out.Failure})
	})
	return err
}

func registerPostArtifacts(ctx context.Context, tx *sql.Tx, job PostJob, artifacts map[string]Blob) error {
	count := len(job.Captions)
	if job.Kind == "clip" {
		count++
		if artifacts["video.mp4"].Key == "" {
			return ErrInvalid
		}
	}
	if len(artifacts) != count {
		return ErrInvalid
	}
	for name, blob := range artifacts {
		if blob.Key == "" || blob.Bytes <= 0 || !identifier.MatchString(name) {
			return ErrInvalid
		}
	}
	for name, blob := range artifacts {
		if err := registerBlob(ctx, tx, blob); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO post_artifacts(job_id,name,blob_key) VALUES(?,?,?)", job.ID, name, blob.Key); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) PostArtifacts(ctx context.Context, id string) ([]PostArtifact, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.name,b.blob_key,b.digest,b.bytes FROM post_artifacts a
		JOIN blobs b ON b.blob_key=a.blob_key AND b.state='ready' WHERE a.job_id=? ORDER BY a.name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []PostArtifact{}
	for rows.Next() {
		var item PostArtifact
		var sum []byte
		if err := rows.Scan(&item.Name, &item.Blob.Key, &sum, &item.Bytes); err != nil {
			return nil, err
		}
		item.Digest, item.Blob.Bytes = hex.EncodeToString(sum), item.Bytes
		copy(item.Blob.Digest[:], sum)
		values = append(values, item)
	}
	return values, rows.Err()
}
