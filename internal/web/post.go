package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
)

const postSourcePath = "/api/post/sources/{source}"

func (s *Server) postRoutes(mux *http.ServeMux, ui fs.FS) {
	mux.HandleFunc("GET /post-studio", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, ui, "post-studio.html")
	})
	mux.HandleFunc("GET /watch/{release}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, ui, "post-watch.html")
	})
	mux.HandleFunc("GET /api/productions/{production}/post/sources", s.handle(s.postSources))
	mux.HandleFunc("POST /api/productions/{production}/post/sources", s.handle(s.pinPostSource))
	mux.HandleFunc("GET "+postSourcePath, s.handle(s.postSource))
	mux.HandleFunc("GET "+postSourcePath+"/transcripts", s.handle(s.postTranscripts))
	mux.HandleFunc("GET "+postSourcePath+"/transcripts/{version}", s.handle(s.postTranscript))
	mux.HandleFunc("POST "+postSourcePath+"/transcripts", s.handle(s.editPostTranscript))
	mux.HandleFunc("POST "+postSourcePath+"/import", s.handle(s.importPostTranscript))
	mux.HandleFunc("GET "+postSourcePath+"/jobs", s.handle(s.postJobs))
	mux.HandleFunc("GET "+postSourcePath+"/jobs/{job}", s.handle(s.postJob))
	mux.HandleFunc("POST "+postSourcePath+"/jobs", s.handle(s.queuePostJob))
	mux.HandleFunc("POST "+postSourcePath+"/jobs/{job}/retry", s.handle(s.retryPostJob))
	mux.HandleFunc("GET "+postSourcePath+"/releases", s.handle(s.postReleases))
	mux.HandleFunc("POST "+postSourcePath+"/releases", s.handle(s.createPostRelease))
	mux.HandleFunc("POST "+postSourcePath+"/releases/{release}/{action}", s.handle(s.reviewPostRelease))
	mux.HandleFunc("GET /media/post-source/{source}/{file...}", s.handle(s.postSourceMedia))
	mux.HandleFunc("GET /media/post-preview/{source}/{job}/{file...}", s.handle(s.postPreview))
	mux.HandleFunc("GET /media/post/{release}/{file...}", s.postPublished)
}

func (s *Server) postSources(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	items, err := s.DB.PostSources(r.Context(), actor, r.PathValue("production"))
	respond(s, w, r, 200, map[string]any{"sources": items, "model_version": s.PostModel}, err)
}

func (s *Server) pinPostSource(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	input, err := decode[struct {
		Track string `json:"track"`
		Audio string `json:"audio_track"`
	}](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	src, parts, err := s.DB.PostSourceCandidate(ctx, actor, r.PathValue("production"), input.Track, input.Audio)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	verified := make([]catalog.PostPart, 0, len(parts))
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return
		}
		if _, err := s.Files.Path(part.Blob, true); err != nil {
			src.Gaps = append(src.Gaps, catalog.PostGap{From: part.From, To: part.From + int64(part.Duration), Reason: "unreadable_fragment"})
			continue
		}
		verified = append(verified, part)
	}
	result, err := s.DB.PinPostSource(ctx, actor, src, verified)
	respond(s, w, r, 201, result, err)
}

func (s *Server) postSource(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.PostSource(r.Context(), actor, r.PathValue("source"))
	respond(s, w, r, 200, result, err)
}

func (s *Server) postTranscripts(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.PostTranscripts(r.Context(), actor, r.PathValue("source"))
	respond(s, w, r, 200, result, err)
}

func (s *Server) postTranscript(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.PostTranscript(r.Context(), actor, r.PathValue("source"), r.PathValue("version"))
	respond(s, w, r, 200, result, err)
}

func (s *Server) editPostTranscript(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	var input catalog.PostTranscriptInput
	parser := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	parser.DisallowUnknownFields()
	if err := parser.Decode(&input); err != nil {
		var limit *http.MaxBytesError
		if !errors.As(err, &limit) {
			err = catalog.ErrInvalid
		}
		s.fail(w, r, err)
		return
	}
	if err := parser.Decode(new(any)); !errors.Is(err, io.EOF) {
		s.fail(w, r, catalog.ErrInvalid)
		return
	}
	result, err := s.DB.SavePostTranscript(r.Context(), actor, r.PathValue("source"), "edit", "manual-v1", input)
	respond(s, w, r, 201, result, err)
}

func (s *Server) importPostTranscript(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	query := r.URL.Query()
	revision, err := number(query.Get("expected_revision"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	cues, err := media.ParsePostCaptions(data)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sum := sha256.Sum256(data)
	result, err := s.DB.SavePostTranscript(r.Context(), actor, r.PathValue("source"), "import", hex.EncodeToString(sum[:]),
		catalog.PostTranscriptInput{Language: query.Get("language"), Expected: revision, Cues: cues})
	respond(s, w, r, 201, result, err)
}

func (s *Server) postJobs(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.PostJobs(r.Context(), actor, r.PathValue("source"))
	respond(s, w, r, 200, result, err)
}

func (s *Server) postJob(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.PostJob(r.Context(), actor, r.PathValue("source"), r.PathValue("job"))
	respond(s, w, r, 200, result, err)
}

func (s *Server) queuePostJob(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	input, err := decode[catalog.PostJobSpec](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if input.Kind == "transcribe" && (s.PostModel == "" || input.Model != s.PostModel) {
		s.fail(w, r, &catalog.ProductionInputError{Field: "model_version", Cause: "select the configured transcriber model"})
		return
	}
	result, err := s.DB.QueuePostJob(r.Context(), actor, r.PathValue("source"), input)
	respond(s, w, r, 202, result, err)
}

func (s *Server) retryPostJob(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.RetryPostJob(r.Context(), actor, r.PathValue("source"), r.PathValue("job"))
	respond(s, w, r, 202, result, err)
}

func (s *Server) postReleases(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	result, err := s.DB.PostReleases(r.Context(), actor, r.PathValue("source"))
	respond(s, w, r, 200, result, err)
}

func (s *Server) createPostRelease(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	input, err := decode[catalog.PostReleaseInput](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	result, err := s.DB.CreatePostRelease(r.Context(), actor, r.PathValue("source"), input)
	respond(s, w, r, 201, result, err)
}

func (s *Server) reviewPostRelease(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	if actor.Role != "owner" {
		s.fail(w, r, catalog.ErrDenied)
		return
	}
	input, err := decode[struct {
		Revision uint64 `json:"revision"`
	}](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	source, id, action := r.PathValue("source"), r.PathValue("release"), r.PathValue("action")
	if action == "publish" {
		if err := s.verifyPostRelease(r, actor, source, id, input.Revision); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	result, err := s.DB.ReviewPostRelease(r.Context(), actor, source, id, action, input.Revision)
	respond(s, w, r, 200, result, err)
}

func (s *Server) verifyPostRelease(r *http.Request, actor catalog.Identity, source, releaseID string, revision uint64) error {
	ctx := r.Context()
	release, err := s.DB.PostRelease(ctx, actor, source, releaseID)
	if err != nil {
		return err
	}
	if release.Revision != revision || (release.State != "review" && release.State != "published") {
		return catalog.ErrConflict
	}
	job, err := s.DB.PostJob(ctx, actor, source, release.Job)
	if err != nil {
		return err
	}
	expected := len(job.Captions)
	if job.Kind == "clip" {
		expected++
	}
	if job.State != "ready" || len(job.Artifacts) != expected {
		return catalog.ErrConflict
	}
	for _, artifact := range job.Artifacts {
		if _, err := s.Files.Path(artifact.Blob, true); err != nil {
			return catalog.ErrConflict
		}
	}
	if job.Kind == "replay" {
		parts, err := s.DB.PostParts(ctx, source, job.From, job.To)
		if err != nil {
			return err
		}
		if err := catalog.CheckPostCoverage(job.From, job.To, parts); err != nil {
			return err
		}
		for _, part := range parts {
			if _, err := s.Files.Path(part.Blob, true); err != nil {
				return &catalog.PostGapError{Gaps: []catalog.PostGap{{From: part.From, To: part.From + int64(part.Duration), Reason: "unreadable_fragment"}}}
			}
		}
	}
	return nil
}
