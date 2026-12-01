package web

import (
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
)

func (s *Server) linearRoutes(mux *http.ServeMux, ui fs.FS) {
	for route, file := range map[string]string{"GET /linear-studio": "linear-studio.html", "GET /guide": "linear-guide.html"} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, ui, file) })
	}
	const channel = "/api/channels/{channel}/linear"
	mux.HandleFunc("GET "+channel+"/programmes", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		v, err := s.DB.Programmes(r.Context(), a, r.PathValue("channel"))
		respond(s, w, r, 200, v, err)
	}))
	mux.HandleFunc("POST "+channel+"/programmes", s.handle(s.registerLinear))
	mux.HandleFunc("GET "+channel+"/schedules", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		v, err := s.DB.CalendarIndex(r.Context(), a, r.PathValue("channel"))
		respond(s, w, r, 200, v, err)
	}))
	mux.HandleFunc("POST "+channel+"/schedules", s.handle(s.saveLinear))
	mux.HandleFunc("PUT "+channel+"/schedules/{id}", s.handle(s.saveLinear))
	mux.HandleFunc("GET "+channel+"/schedules/{id}", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		v, err := s.DB.AirReport(r.Context(), a, r.PathValue("channel"), r.PathValue("id"))
		respond(s, w, r, 200, v, err)
	}))
	mux.HandleFunc("POST "+channel+"/schedules/{id}/approve", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		in, err := decode[struct {
			Revision int `json:"revision"`
		}](w, r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		v, err := s.DB.ApproveCalendar(r.Context(), a, r.PathValue("channel"), r.PathValue("id"), in.Revision)
		respond(s, w, r, 200, v, err)
	}))
	mux.HandleFunc("POST "+channel+"/schedules/{id}/interrupt", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		in, err := decode[struct {
			Preview   string `json:"preview_id"`
			Programme string `json:"programme_id"`
			Policy    string `json:"return_policy"`
		}](w, r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		v, err := s.DB.Interrupt(r.Context(), a, r.PathValue("channel"), r.PathValue("id"), in.Preview, in.Programme, in.Policy)
		respond(s, w, r, 200, v, err)
	}))
	mux.HandleFunc("POST "+channel+"/schedules/{id}/makeup", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		in, err := decode[struct {
			Slot  int       `json:"slot"`
			Start time.Time `json:"starts"`
		}](w, r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		v, err := s.DB.ScheduleMakeup(r.Context(), a, r.PathValue("channel"), r.PathValue("id"), in.Slot, in.Start)
		respond(s, w, r, 201, map[string]string{"schedule": v}, err)
	}))
	mux.HandleFunc("GET "+channel+"/guide", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		zone := r.URL.Query().Get("zone")
		if zone == "" {
			zone = "UTC"
		}
		v, err := s.DB.LinearGuide(r.Context(), a, r.PathValue("channel"), zone, time.Now().UTC())
		respond(s, w, r, 200, v, err)
	}))
	mux.HandleFunc("PUT /api/linear/regions/{viewer}", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		in, err := decode[struct {
			Region string `json:"region"`
		}](w, r)
		if err == nil {
			err = s.DB.SetViewerRegion(r.Context(), a, r.PathValue("viewer"), in.Region)
		}
		respond(s, w, r, 200, map[string]string{"region": in.Region}, err)
	}))
	mux.HandleFunc("POST /api/linear/{id}/reservations/{slot}", s.handle(func(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
		slot, err := strconv.Atoi(r.PathValue("slot"))
		if err != nil {
			s.fail(w, r, catalog.ErrInvalid)
			return
		}
		err = s.DB.ReserveLinear(r.Context(), a, r.PathValue("id"), slot)
		respond(s, w, r, 200, map[string]int{"slot": slot}, err)
	}))
	mux.HandleFunc("GET /media/linear/{id}/{file...}", s.handle(s.airMedia))
}
func (s *Server) saveLinear(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
	in, err := decode[struct {
		catalog.CalendarInput
		Revision int `json:"revision"`
	}](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v, err := s.DB.SaveCalendar(r.Context(), a, r.PathValue("channel"), r.PathValue("id"), in.Revision, in.CalendarInput)
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	respond(s, w, r, status, v, err)
}
func (s *Server) registerLinear(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
	in, err := decode[catalog.ProgrammeInput](w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, ch := r.Context(), r.PathValue("channel")
	src, job, err := s.DB.LinearMaterial(ctx, a, ch, in.Release)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	artifacts, err := s.DB.PostArtifacts(ctx, job.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tracks := []string{}
	var clip catalog.Blob
	for _, v := range artifacts {
		if v.Name == "video.mp4" {
			clip = v.Blob
		}
		if lang, ok := strings.CutSuffix(v.Name, ".vtt"); ok {
			tracks = append(tracks, lang)
		}
	}
	var parts []catalog.LinearPart
	if job.Kind == "clip" {
		parts, err = s.FFmpeg.LinearClip(ctx, s.Files, clip, job.To-job.From)
	} else {
		var original []catalog.PostPart
		original, err = s.DB.PostParts(ctx, src.ID, 0, src.Duration)
		if err == nil {
			err = catalog.CheckPostCoverage(0, src.Duration, original)
		}
		if err == nil {
			for _, v := range original {
				if _, err = s.Files.Path(v.Blob, true); err != nil {
					break
				}
				parts = append(parts, catalog.LinearPart{From: v.From, Duration: v.Duration, Blob: v.Blob})
			}
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.DB.RegisterProgramme(ctx, a, ch, in, parts, tracks)
	respond(s, w, r, 201, p, err)
}
func (s *Server) airMedia(w http.ResponseWriter, r *http.Request, a catalog.Identity) {
	name := r.PathValue("file")
	slot := -1
	if strings.HasPrefix(name, "slot/") {
		bits := strings.Split(name, "/")
		if len(bits) != 3 {
			s.fail(w, r, catalog.ErrMissing)
			return
		}
		var parseErr error
		slot, parseErr = strconv.Atoi(bits[1])
		if parseErr != nil || slot < 0 {
			s.fail(w, r, catalog.ErrMissing)
			return
		}
		name = bits[2]
	}
	seq := 0
	var err error
	switch {
	case name == "index.m3u8" || name == "guide.json" || strings.HasSuffix(name, ".vtt"):
	case strings.HasSuffix(name, ".ts"):
		seq, err = strconv.Atoi(strings.TrimSuffix(name, ".ts"))
		if err != nil || seq <= 0 {
			s.fail(w, r, catalog.ErrMissing)
			return
		}
	default:
		s.fail(w, r, catalog.ErrMissing)
		return
	}
	items, finished, err := s.DB.LinearMedia(r.Context(), a, r.PathValue("id"), seq, time.Now().UTC())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if slot >= 0 {
		items = slices.DeleteFunc(items, func(segment catalog.AirSegment) bool {
			return segment.Slot != slot || segment.Kind == "interrupt" || segment.Kind == "filler"
		})
		if len(items) == 0 {
			s.fail(w, r, catalog.ErrMissing)
			return
		}
	}
	if seq > 0 {
		s.file(w, r, items[0].Blob, name, "video/mp2t")
		return
	}
	if name == "guide.json" {
		var languages []string
		for _, seg := range items {
			for _, v := range seg.Languages {
				if !slices.Contains(languages, v) {
					languages = append(languages, v)
				}
			}
		}
		reply(w, 200, map[string]any{"languages": languages, "finished": finished})
		return
	}
	if lang, ok := strings.CutSuffix(name, ".vtt"); ok {
		s.airCaptions(w, r, items, lang)
		return
	}
	var body strings.Builder
	duration := 0
	for _, seg := range items {
		duration = max(duration, seg.Duration)
	}
	fmt.Fprintf(&body, "#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n", (duration+999)/1000, items[0].Sequence)
	for i, v := range items {
		if i > 0 {
			body.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&body, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:%.3f,\n%d.ts\n", v.Start.UTC().Format(time.RFC3339Nano), float64(v.Duration)/1000, v.Sequence)
	}
	if finished {
		body.WriteString("#EXT-X-ENDLIST\n")
	}
	writePlaylist(w, body.String())
}
func (s *Server) airCaptions(w http.ResponseWriter, r *http.Request, items []catalog.AirSegment, lang string) {
	var out []media.Cue
	var clock int64
	cache := map[string][]media.Cue{}
	available := false
	for _, seg := range items {
		if slices.Contains(seg.Languages, lang) {
			available = true
			cues, loaded := cache[seg.Job]
			if !loaded {
				artifacts, err := s.DB.PostArtifacts(r.Context(), seg.Job)
				if err != nil {
					s.fail(w, r, err)
					return
				}
				for _, asset := range artifacts {
					if asset.Name != lang+".vtt" {
						continue
					}
					file, err := s.Files.Open(asset.Blob)
					if err != nil {
						s.fail(w, r, err)
						return
					}
					raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
					file.Close()
					if err != nil {
						s.fail(w, r, err)
						return
					}
					cues, err = media.ParseVTT(raw)
					if err != nil {
						s.fail(w, r, err)
						return
					}
				}
				cache[seg.Job] = cues
			}
			for _, cue := range media.TrimCues(cues, seg.Source, seg.Source+int64(seg.Duration)) {
				cue.Start += clock
				cue.End += clock
				out = append(out, cue)
			}
		}
		clock += int64(seg.Duration)
	}
	if !available {
		s.fail(w, r, catalog.ErrMissing)
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	_, _ = io.WriteString(w, media.VTT(out, 0, clock))
}
