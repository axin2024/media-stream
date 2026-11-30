package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"strings"

	"github.com/axin2024/media-stream/internal/catalog"
)

var srtTiming = regexp.MustCompile(`(?m)^[\t ]*([0-9]{2,3}:[0-5][0-9]:[0-5][0-9]),([0-9]{3})[\t ]+-->[\t ]+([0-9]{2,3}:[0-5][0-9]:[0-5][0-9]),([0-9]{3})[\t ]*$`)

func ParsePostCaptions(data []byte) ([]catalog.PostCue, error) {
	raw := strings.TrimPrefix(string(data), "\ufeff")
	if !strings.HasPrefix(raw, "WEBVTT") {
		raw = strings.ReplaceAll(raw, "\r\n", "\n")
		if !srtTiming.MatchString(raw) {
			return nil, catalog.ErrInvalid
		}
		raw = "WEBVTT\n\n" + srtTiming.ReplaceAllString(raw, "${1}.${2} --> ${3}.${4}")
	}
	values, err := ParseVTT([]byte(raw))
	if err != nil {
		return nil, catalog.ErrInvalid
	}
	cues := make([]catalog.PostCue, 0, len(values))
	for _, cue := range values {
		cues = append(cues, catalog.PostCue{From: cue.Start, To: cue.End, Text: cue.Text})
	}
	return cues, nil
}

type PostProcessor struct {
	Path  string
	Model string
}

func (p PostProcessor) Transcribe(ctx context.Context, wav string, job catalog.PostJob) ([]catalog.PostCue, []catalog.PostGap, error) {
	if p.Path == "" || p.Model == "" || p.Model != job.Model {
		return nil, nil, errors.New("configured transcriber or pinned model unavailable")
	}
	command := exec.CommandContext(ctx, p.Path, "--input", wav, "--language", job.Language, "--model", job.Model)
	var raw limitedTranscript
	command.Stdout = &raw
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return nil, nil, err
	}
	var value struct {
		Cues []catalog.PostCue `json:"cues"`
	}
	decoder := json.NewDecoder(&raw.Buffer)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return nil, nil, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, nil, catalog.ErrInvalid
	}
	review := []catalog.PostGap{}
	for i := range value.Cues {
		cue := &value.Cues[i]
		if cue.From < 0 || cue.To <= cue.From || cue.To > job.To-job.From {
			return nil, nil, catalog.ErrInvalid
		}
		cue.From += job.From
		cue.To += job.From
		if cue.Confidence == nil || *cue.Confidence < 0.7 {
			review = append(review, catalog.PostGap{From: cue.From, To: cue.To, Reason: "low_confidence"})
		}
	}
	return value.Cues, review, nil
}

type limitedTranscript struct {
	bytes.Buffer
}

func (b *limitedTranscript) Write(p []byte) (int, error) {
	if len(p) > 1<<20-b.Len() {
		return 0, ErrTooLarge
	}
	return b.Buffer.Write(p)
}

func (f FFmpeg) VerifyPostClip(ctx context.Context, path string) error {
	return f.run(ctx, "-v", "error", "-xerror", "-nostdin", "-protocol_whitelist", "file",
		"-i", path, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
}
