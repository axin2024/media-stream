package web

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
)

func (s *Server) recordings(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	list := s.DB.Recordings
	if r.URL.Query().Get("include_active") == "1" {
		list = s.DB.RecordingDirectory
	}
	values, err := list(r.Context(), id, r.URL.Query().Get("before"))
	respond(s, w, r, 200, page(values, func(v catalog.Recording) string { return v.ID }), err)
}

func (s *Server) recording(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	read := s.DB.Recording
	if r.URL.Query().Get("include_active") == "1" {
		read = s.DB.RecordingDirectoryEntry
	}
	value, err := read(r.Context(), id, r.PathValue("id"))
	respond(s, w, r, 200, value, err)
}

func (s *Server) visibility(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	input, err := decode[struct {
		Revision uint64     `json:"revision"`
		Until    *time.Time `json:"visible_until"`
		Hide     bool       `json:"hide"`
	}](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	value, err := s.DB.SetVisibility(r.Context(), id, r.PathValue("id"), input.Revision, input.Until, input.Hide)
	respond(s, w, r, 200, value, err)
}

func (s *Server) visibilityBatches(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	var before uint64
	if raw := r.URL.Query().Get("before"); raw != "" {
		var err error
		before, err = number(raw)
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	items, err := s.DB.VisibilityBatches(r.Context(), id, before)
	var next string
	if len(items) > 25 {
		items = items[:25]
		next = strconv.FormatUint(items[len(items)-1].ID, 10)
	}
	respond(s, w, r, 200, map[string]any{"items": items, "next": next}, err)
}

func (s *Server) visibilityBatch(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	value, err := s.DB.VisibilityBatch(r.Context(), id, r.PathValue("key"))
	respond(s, w, r, 200, value, err)
}

func (s *Server) prepareVisibilityBatch(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	input, err := decode[catalog.VisibilityBatchRequest](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	value, err := s.DB.PrepareVisibilityBatch(r.Context(), id, r.PathValue("key"), input)
	respond(s, w, r, 200, value, err)
}

func (s *Server) executeVisibilityBatch(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	value, err := s.DB.ExecuteVisibilityBatch(r.Context(), id, r.PathValue("key"))
	respond(s, w, r, 200, value, err)
}

func (s *Server) captions(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	value, err := s.DB.Captions(r.Context(), id, r.PathValue("id"))
	respond(s, w, r, 200, value, err)
}

func (s *Server) captionPreview(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	if id.Role != "editor" && id.Role != "owner" {
		s.fail(w, r, catalog.ErrDenied)
		return
	}
	query := r.URL.Query()
	from, errFrom := number(query.Get("from_ms"))
	to, errTo := number(query.Get("to_ms"))
	if errFrom != nil || errTo != nil || !catalog.ValidEditRange(int64(from), int64(to)) {
		s.fail(w, r, catalog.ErrInvalid)
		return
	}
	ctx := r.Context()
	recording, err := s.DB.Recording(ctx, id, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if int64(to) > recording.DurationMS {
		s.fail(w, r, catalog.ErrInvalid)
		return
	}
	track, err := s.DB.Caption(ctx, id, recording.Session, r.PathValue("caption"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	file, err := s.Files.Open(track.Blob)
	if err != nil {
		s.fail(w, r, catalog.ErrMissing)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	cues, err := media.ParseVTT(data)
	respond(s, w, r, 200, media.TrimCues(cues, int64(from), int64(to)), err)
}

func (s *Server) captionUpload(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	if id.Role != "editor" && id.Role != "owner" {
		s.fail(w, r, catalog.ErrDenied)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := media.ParseVTT(data); err != nil {
		s.fail(w, r, catalog.ErrInvalid)
		return
	}
	blob, err := s.Files.Save(bytes.NewReader(data), 1<<20)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	value, err := s.DB.AddCaption(r.Context(), id, r.PathValue("id"), r.PathValue("lang"), r.Header.Get("Idempotency-Key"), blob)
	if (err == nil && value.Blob.Key != blob.Key) || safeToDiscard(err) {
		s.removeUnused(blob)
	}
	respond(s, w, r, 201, value, err)
}

func (s *Server) edits(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	values, err := s.DB.Edits(r.Context(), id, r.PathValue("id"), r.URL.Query().Get("after"))
	respond(s, w, r, 200, page(values, func(v catalog.Edit) string { return v.ID }), err)
}

func (s *Server) edit(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	value, err := s.DB.Edit(r.Context(), id, r.PathValue("id"))
	respond(s, w, r, 200, value, err)
}

func (s *Server) createEdit(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	input, err := decode[catalog.EditRequest](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	value, err := s.DB.CreateEdit(r.Context(), id, r.PathValue("id"), r.Header.Get("Idempotency-Key"), input)
	respond(s, w, r, 202, value, err)
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	value, err := s.DB.Nodes(r.Context(), id)
	respond(s, w, r, 200, value, err)
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request, id catalog.Identity) {
	var since time.Time
	if raw := r.URL.Query().Get("since"); raw != "" {
		var err error
		since, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			s.fail(w, r, catalog.ErrInvalid)
			return
		}
	}
	value, err := s.DB.Usage(r.Context(), id, since)
	respond(s, w, r, 200, value, err)
}
