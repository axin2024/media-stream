package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/axin2024/media-stream/internal/catalog"
)

// Segment a reviewed clip once at registration so cuts and takeover use independent keyframes.
func (f FFmpeg) LinearClip(ctx context.Context, files *Files, input catalog.Blob, duration int64) ([]catalog.LinearPart, error) {
	source, err := files.Path(input, true)
	if err != nil {
		return nil, err
	}
	dir, clean, err := files.Workspace()
	if err != nil {
		return nil, err
	}
	defer clean()
	index := filepath.Join(dir, "index.m3u8")
	args := []string{"-hide_banner", "-v", "error", "-nostdin", "-protocol_whitelist", "file,pipe", "-i", source, "-map", "0:v:0", "-map", "0:a:0?", "-t", fmt.Sprintf("%.3f", float64(duration)/1000),
		"-map_metadata", "-1", "-c:v", "libx264", "-threads", strconv.Itoa(max(1, f.Threads)), "-preset", "veryfast", "-pix_fmt", "yuv420p", "-r", "25", "-g", "50", "-keyint_min", "50", "-sc_threshold", "0",
		"-c:a", "aac", "-ar", "48000", "-f", "hls", "-hls_time", "2", "-hls_list_size", "0", "-hls_playlist_type", "vod", "-hls_flags", "independent_segments", "-hls_segment_filename", filepath.Join(dir, "part%06d.ts"), index}
	if err = f.run(ctx, args...); err != nil {
		return nil, err
	}
	body, err := os.ReadFile(index)
	if err != nil {
		return nil, err
	}
	out := []catalog.LinearPart{}
	var pos int64
	var length int
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#EXTINF:") {
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			v, err := strconv.ParseFloat(value, 64)
			if err != nil || v <= 0 || v > 10 {
				return nil, errors.New("unexpected clip segment duration")
			}
			length = int(math.Round(v * 1000))
			continue
		}
		if line == "" || line[0] == '#' {
			continue
		}
		if line != fmt.Sprintf("part%06d.ts", len(out)) || length == 0 {
			return nil, errors.New("invalid generated playlist")
		}
		blob, err := files.SavePath(filepath.Join(dir, line), MaxFragmentBytes)
		if err != nil {
			return nil, err
		}
		out = append(out, catalog.LinearPart{From: pos, Duration: length, Blob: blob, Generated: true})
		pos += int64(length)
		length = 0
	}
	if len(out) == 0 || pos != duration {
		return nil, errors.New("generated clip length differs from the approved duration")
	}
	return out, nil
}
