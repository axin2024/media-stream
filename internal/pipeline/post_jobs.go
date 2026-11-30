package pipeline

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
)

func (w *Worker) runPostJob(ctx context.Context, job catalog.PostJob) error {
	result, err := withLease(ctx, func(ctx context.Context) error {
		return w.Catalog.RenewPostJob(ctx, job)
	}, func(ctx context.Context) catalog.PostOutcome {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
		defer cancel()
		return w.renderPostJob(ctx, job)
	})
	if err != nil {
		return err
	}
	return w.Catalog.FinishPostJob(ctx, job, result)
}

func (w *Worker) renderPostJob(ctx context.Context, job catalog.PostJob) catalog.PostOutcome {
	failure := func(code string, err error) catalog.PostOutcome {
		w.Log.Warn("post-production job failed", "job", job.ID, "code", code, "error", err)
		return catalog.PostOutcome{Failure: code}
	}
	source, subtitles, err := w.Catalog.PostJobInputs(ctx, job)
	if err != nil {
		return failure("source_unavailable", err)
	}
	parts, err := w.Catalog.PostParts(ctx, source.ID, job.From, job.To)
	if err != nil {
		return failure("source_unavailable", err)
	}
	if err := catalog.CheckPostCoverage(job.From, job.To, parts); err != nil {
		return failure("recording_gap", err)
	}
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return failure("job_timeout", err)
		}
		if _, err := w.Files.Path(part.Blob, true); err != nil {
			return failure("source_unreadable", err)
		}
	}
	if job.Kind == "transcribe" {
		cues, notes, err := w.transcribePost(ctx, job, parts)
		if err != nil {
			return failure("transcriber_failed", err)
		}
		return catalog.PostOutcome{Transcript: &catalog.PostTranscriptInput{Cues: cues}, Notes: notes}
	}
	artifacts := make(map[string]catalog.Blob, len(subtitles)+1)
	for _, subtitle := range subtitles {
		blob, err := w.exportPostCaption(job, subtitle)
		if err != nil {
			return failure("subtitle_export_failed", err)
		}
		artifacts[subtitle.Language+".vtt"] = blob
	}
	if job.Kind == "clip" {
		blob, err := w.exportPostClip(ctx, job, parts)
		if err != nil {
			return failure("clip_export_failed", err)
		}
		artifacts["video.mp4"] = blob
	}
	return catalog.PostOutcome{Artifacts: artifacts}
}

func (w *Worker) exportPostCaption(job catalog.PostJob, transcript catalog.PostTranscript) (catalog.Blob, error) {
	cues := make([]media.Cue, 0, len(transcript.Cues))
	for _, cue := range transcript.Cues {
		cues = append(cues, media.Cue{Start: cue.From, End: cue.To, Text: cue.Text})
	}
	body := media.VTT(cues, job.From, job.To)
	readback, err := media.ParseVTT([]byte(body))
	if err != nil || !slices.Equal(readback, media.TrimCues(cues, job.From, job.To)) {
		return catalog.Blob{}, fmt.Errorf("subtitle %s could not be read back", transcript.Language)
	}
	blob, err := w.Files.Save(strings.NewReader(body), 1<<20)
	if err == nil {
		_, err = w.Files.Path(blob, true)
	}
	return blob, err
}

func (w *Worker) exportPostClip(ctx context.Context, job catalog.PostJob, parts []catalog.PostPart) (catalog.Blob, error) {
	dir, cleanup, err := w.Files.Workspace()
	if err != nil {
		return catalog.Blob{}, err
	}
	defer cleanup()
	fragments := make([]catalog.ClipFragment, 0, len(parts))
	for _, p := range parts {
		fragments = append(fragments, catalog.ClipFragment{Blobs: []catalog.Blob{p.Blob}, MediaStart: p.From, Duration: p.Duration})
	}
	target := filepath.Join(dir, "clip.mp4")
	from, to, err := w.FFmpeg.Clip(ctx, w.Files, dir, fragments, job.From, job.To, target)
	if err != nil {
		return catalog.Blob{}, err
	}
	if from != job.From || to != job.To {
		return catalog.Blob{}, catalog.ErrConflict
	}
	if err := w.FFmpeg.VerifyPostClip(ctx, target); err != nil {
		return catalog.Blob{}, err
	}
	blob, err := w.Files.SavePath(target, 1<<30)
	if err == nil {
		_, err = w.Files.Path(blob, true)
	}
	return blob, err
}

func (w *Worker) transcribePost(ctx context.Context, job catalog.PostJob, parts []catalog.PostPart) ([]catalog.PostCue, []catalog.PostGap, error) {
	dir, cleanup, err := w.Files.Workspace()
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()
	timeline := make([]catalog.Segment, 0, len(parts))
	for _, p := range parts {
		timeline = append(timeline, catalog.Segment{Seq: p.Seq, Blob: p.Blob})
	}
	wav := filepath.Join(dir, "programme.wav")
	if err := w.FFmpeg.ProductionArchiveAudio(ctx, w.Files, timeline, job.From/catalog.ProductionFrameMS, job.To/catalog.ProductionFrameMS, wav); err != nil {
		return nil, nil, err
	}
	return w.PostProcessor.Transcribe(ctx, wav, job)
}
