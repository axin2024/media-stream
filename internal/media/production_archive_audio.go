package media

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/axin2024/media-stream/internal/catalog"
)

// ProductionArchiveAudio extracts PCM in programme-frame order from published TS segments.
func (f FFmpeg) ProductionArchiveAudio(ctx context.Context, files *Files, parts []catalog.Segment, from, to int64, output string) error {
	input := filepath.Join(filepath.Dir(output), "programme.ts")
	if err := stageProgrammeFragments(ctx, files, parts, input); err != nil {
		return err
	}
	// Programme TS starts at one second. Its AAC packets are rounded upward to
	// the next packet boundary, so the first frame may start before the first packet.
	start := catalog.ProductionAudioRate + from*samplesPerFrame
	end := catalog.ProductionAudioRate + to*samplesPerFrame
	filter := fmt.Sprintf("aresample=48000:async=1:first_pts=%d,atrim=end_pts=%d,asetpts=N/SR/TB", start, end)
	return f.run(ctx, "-v", "error", "-nostdin", "-y", "-copyts", "-threads", strconv.Itoa(f.Threads),
		"-filter_threads", strconv.Itoa(f.Threads), "-protocol_whitelist", "file", "-f", "mpegts", "-i", input,
		"-map", "0:a:0", "-vn", "-af", filter, "-c:a", "pcm_s16le", "-ac", "2", "-f", "wav", output)
}

func stageProgrammeFragments(ctx context.Context, files *Files, parts []catalog.Segment, path string) error {
	output, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer output.Close()
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		file, err := files.Open(part.Blob)
		if err != nil {
			return err
		}
		written, err := io.Copy(output, file)
		file.Close()
		if err != nil {
			return err
		}
		if written != part.Blob.Bytes {
			return fmt.Errorf("programme fragment %d: %w", part.Seq, io.ErrUnexpectedEOF)
		}
	}
	return output.Close()
}
