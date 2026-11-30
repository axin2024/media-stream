package catalog

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

type PostCue struct {
	From       int64    `json:"start_ms"`
	To         int64    `json:"end_ms"`
	Text       string   `json:"text"`
	Confidence *float64 `json:"confidence,omitempty"`
}

type PostTranscriptInput struct {
	Language      string    `json:"language"`
	Expected      uint64    `json:"expected_revision"`
	Cues          []PostCue `json:"cues"`
	ResolveReview bool      `json:"resolve_review,omitempty"`
}

type PostTranscript struct {
	ID            string    `json:"id"`
	Source        string    `json:"source_id"`
	Language      string    `json:"language"`
	Revision      uint64    `json:"revision"`
	BaseRevision  uint64    `json:"base_revision"`
	Method        string    `json:"method"`
	SourceVersion string    `json:"source_version"`
	Digest        string    `json:"sha256"`
	Cues          []PostCue `json:"cues,omitempty"`
	Review        []PostGap `json:"review_notes"`
	Author        string    `json:"author"`
	Created       time.Time `json:"created_at"`
}

const postTranscriptFields = `id,source_id,language,revision,base_revision,method,source_version,content_digest,cues,review_notes,author,created_at`

func scanPostTranscript(row scanner) (PostTranscript, error) {
	var item PostTranscript
	var sum, cues, notes []byte
	err := row.Scan(&item.ID, &item.Source, &item.Language, &item.Revision, &item.BaseRevision,
		&item.Method, &item.SourceVersion, &sum, &cues, &notes, &item.Author, &item.Created)
	if err != nil {
		return item, missing(err)
	}
	item.Digest = hex.EncodeToString(sum)
	if len(cues) != 0 {
		if err := json.Unmarshal(cues, &item.Cues); err != nil {
			return item, err
		}
	}
	return item, json.Unmarshal(notes, &item.Review)
}

func readPostTranscript(ctx context.Context, db queryer, source, id string) (PostTranscript, error) {
	return scanPostTranscript(db.QueryRowContext(ctx, "SELECT "+postTranscriptFields+" FROM post_transcripts WHERE source_id=? AND id=?", source, id))
}

func (s *Store) PostTranscript(ctx context.Context, actor Identity, id, version string) (PostTranscript, error) {
	if _, err := authorizedPostSource(ctx, s.db, actor, id, false); err != nil {
		return PostTranscript{}, err
	}
	return readPostTranscript(ctx, s.db, id, version)
}

func (s *Store) PostTranscripts(ctx context.Context, actor Identity, id string) ([]PostTranscript, error) {
	if _, err := authorizedPostSource(ctx, s.db, actor, id, false); err != nil {
		return nil, err
	}
	headings := strings.Replace(postTranscriptFields, ",cues,", ",NULL,", 1)
	rows, err := s.db.QueryContext(ctx, "SELECT "+headings+" FROM post_transcripts WHERE source_id=? ORDER BY language,revision DESC LIMIT 500", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PostTranscript{}
	for rows.Next() {
		value, err := scanPostTranscript(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, value)
	}
	return items, rows.Err()
}

func validPostCues(source PostSource, cues []PostCue) error {
	if len(cues) == 0 || len(cues) > 20000 {
		return ErrInvalid
	}
	var cursor int64
	for _, cue := range cues {
		if cue.From < cursor || cue.From >= cue.To || cue.To > source.Duration ||
			strings.TrimSpace(cue.Text) == "" || len(cue.Text) > 4096 || !utf8.ValidString(cue.Text) ||
			strings.ContainsAny(cue.Text, "\x00\r") || strings.Contains(cue.Text, "\n\n") {
			return &ProductionInputError{Field: "cues", Cause: "subtitle cues must be nonempty, nonoverlapping, and within the recording"}
		}
		if cue.Confidence != nil && (*cue.Confidence < 0 || *cue.Confidence > 1) {
			return ErrInvalid
		}
		cursor = cue.To
	}
	return nil
}

func validatePostTranscriptRange(source PostSource, items []PostCue) error {
	if err := validPostCues(source, items); err != nil {
		return err
	}
	for _, item := range items {
		if err := source.CheckRange(item.From, item.To); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SavePostTranscript(ctx context.Context, actor Identity, source, method, version string, input PostTranscriptInput) (PostTranscript, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (PostTranscript, error) {
		src, err := authorizedPostSource(ctx, tx, actor, source, true)
		if err != nil {
			return PostTranscript{}, err
		}
		if method != "import" && method != "edit" {
			return PostTranscript{}, ErrInvalid
		}
		if err := validatePostTranscriptRange(src, input.Cues); err != nil {
			return PostTranscript{}, err
		}
		return savePostTranscript(ctx, tx, src, method, version, actor.Label, input, nil)
	})
}

func savePostTranscript(ctx context.Context, tx *sql.Tx, src PostSource, method, version, author string, input PostTranscriptInput, notes []PostGap) (PostTranscript, error) {
	if !languageTag.MatchString(input.Language) || !requestKey.MatchString(version) {
		return PostTranscript{}, ErrInvalid
	}
	lang := strings.ToLower(input.Language)
	for i := range input.Cues {
		input.Cues[i].Text = strings.TrimSpace(input.Cues[i].Text)
	}
	text, err := json.Marshal(input.Cues)
	if err != nil {
		return PostTranscript{}, err
	}
	if len(text) > 1<<20 {
		return PostTranscript{}, ErrInvalid
	}
	sum := digest(struct {
		Cues     []PostCue
		Reviewed bool
	}{input.Cues, input.ResolveReview})
	item, err := scanPostTranscript(tx.QueryRowContext(ctx, "SELECT "+postTranscriptFields+` FROM post_transcripts
		WHERE source_id=? AND language=? AND method=? AND source_version=? AND base_revision=? AND content_digest=?`,
		src.ID, lang, method, version, input.Expected, sum[:]))
	if err == nil {
		return item, nil
	}
	if !errors.Is(err, ErrMissing) {
		return item, err
	}
	last, err := latestPostTranscript(ctx, tx, src.ID, lang)
	if err != nil && !errors.Is(err, ErrMissing) {
		return item, err
	}
	if input.Expected != last.Revision {
		return item, ErrConflict
	}
	if notes == nil {
		notes = []PostGap{}
		if !input.ResolveReview {
			notes = append(notes, last.Review...)
		}
	}
	noteJSON, err := json.Marshal(notes)
	if err != nil {
		return item, err
	}
	id := key()
	if _, err := tx.ExecContext(ctx, `INSERT INTO post_transcripts(id,source_id,language,revision,base_revision,method,
		source_version,content_digest,cues,review_notes,author) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		id, src.ID, lang, input.Expected+1, input.Expected, method, version, sum[:], text, noteJSON, author); err != nil {
		return item, err
	}
	transcript, err := readPostTranscript(ctx, tx, src.ID, id)
	if err != nil {
		return transcript, err
	}
	return transcript, audit(ctx, tx, src.Recording, "post_transcript_saved", author, map[string]any{
		"source_id": src.ID, "transcript_id": transcript.ID, "language": transcript.Language, "revision": transcript.Revision, "sha256": transcript.Digest})
}

func latestPostTranscript(ctx context.Context, db queryer, src, lang string) (PostTranscript, error) {
	return scanPostTranscript(db.QueryRowContext(ctx, "SELECT "+postTranscriptFields+
		" FROM post_transcripts WHERE source_id=? AND language=? ORDER BY revision DESC LIMIT 1", src, lang))
}
