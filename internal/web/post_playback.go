package web

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/axin2024/media-stream/internal/catalog"
)

func (s *Server) postSourceMedia(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	source, err := s.DB.PostSource(r.Context(), actor, r.PathValue("source"))
	if err == nil {
		_, err = s.DB.Playback(r.Context(), actor, source.Recording, true)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.postReplay(w, r, source, r.PathValue("file"))
}

func (s *Server) postPreview(w http.ResponseWriter, r *http.Request, actor catalog.Identity) {
	source, err := s.DB.PostSource(r.Context(), actor, r.PathValue("source"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	job, err := s.DB.PostJob(r.Context(), actor, source.ID, r.PathValue("job"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if job.Kind == "replay" {
		if _, err := s.DB.Playback(r.Context(), actor, source.Recording, true); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.postMedia(w, r, source, job, "", r.PathValue("file"))
}

func (s *Server) postPublished(w http.ResponseWriter, r *http.Request) {
	secret := bearer(r)
	if secret == "" {
		if cookie, err := r.Cookie("media_access"); err == nil {
			secret = cookie.Value
		}
	}
	var actor catalog.Identity
	if secret != "" {
		value, err := s.DB.Identify(r.Context(), secret)
		if err == nil {
			actor = value
		}
	}
	source, job, title, err := s.DB.PublishedPostMedia(r.Context(), actor, r.PathValue("release"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if r.PathValue("file") == "manifest.json" || strings.HasSuffix(r.PathValue("file"), ".vtt") || job.Kind == "clip" {
		job.Artifacts, err = s.DB.PostArtifacts(r.Context(), job.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.postMedia(w, r, source, job, title, r.PathValue("file"))
}

func (s *Server) postMedia(w http.ResponseWriter, r *http.Request, source catalog.PostSource, job catalog.PostJob, title, name string) {
	if job.State != "ready" || job.Kind == "transcribe" {
		s.fail(w, r, catalog.ErrMissing)
		return
	}
	if name == "manifest.json" {
		programme := "index.m3u8"
		if job.Kind == "clip" {
			programme = "video.mp4"
		}
		tracks := []map[string]string{}
		for _, artifact := range job.Artifacts {
			if lang, ok := strings.CutSuffix(artifact.Name, ".vtt"); ok {
				tracks = append(tracks, map[string]string{"language": lang, "file": artifact.Name})
			}
		}
		reply(w, 200, map[string]any{"title": title, "kind": job.Kind, "media": programme,
			"from_ms": job.From, "to_ms": job.To, "tracks": tracks})
		return
	}
	for _, artifact := range job.Artifacts {
		if artifact.Name == name {
			mime := "text/vtt; charset=utf-8"
			if name == "video.mp4" {
				mime = "video/mp4"
			}
			s.file(w, r, artifact.Blob, name, mime)
			return
		}
	}
	if job.Kind == "replay" {
		s.postReplay(w, r, source, name)
		return
	}
	s.fail(w, r, catalog.ErrMissing)
}

func (s *Server) postReplay(w http.ResponseWriter, r *http.Request, source catalog.PostSource, name string) {
	ctx := r.Context()
	if name == "index.m3u8" {
		parts, err := s.DB.PostParts(ctx, source.ID, 0, source.Duration)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err := catalog.CheckPostCoverage(0, source.Duration, parts); err != nil && !strings.HasPrefix(r.URL.Path, "/media/post-source/") {
			s.fail(w, r, err)
			return
		}
		writePlaylist(w, postPlaylist(source.Duration, parts))
		return
	}
	raw, ok := strings.CutPrefix(name, "parts/")
	raw, ts := strings.CutSuffix(raw, ".ts")
	seq, err := number(raw)
	if !ok || !ts || err != nil {
		s.fail(w, r, catalog.ErrMissing)
		return
	}
	part, err := s.DB.PostPart(ctx, source.ID, seq)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.file(w, r, part.Blob, name, "video/mp2t")
}

func postPlaylist(duration int64, parts []catalog.PostPart) string {
	var body strings.Builder
	var cursor int64
	var maxDuration int64
	var previousEpoch uint64
	gap := func(end int64) {
		maxDuration = max(maxDuration, end-cursor)
		fmt.Fprintf(&body, "#EXT-X-GAP\n#EXTINF:%.3f,\ngap-%d.ts\n", float64(end-cursor)/1000, cursor)
	}
	for _, p := range parts {
		skipped := p.From > cursor
		if skipped {
			gap(p.From)
		}
		if skipped || (cursor != 0 && previousEpoch != p.Epoch) {
			body.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&body, "#EXTINF:%.3f,\nparts/%d.ts\n", float64(p.Duration)/1000, p.Seq)
		cursor = p.From + int64(p.Duration)
		maxDuration = max(maxDuration, int64(p.Duration))
		previousEpoch = p.Epoch
	}
	if cursor < duration {
		gap(duration)
	}
	return fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n%s#EXT-X-ENDLIST\n",
		(maxDuration+999)/1000, body.String())
}
