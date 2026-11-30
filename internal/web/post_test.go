package web

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
	"github.com/axin2024/media-stream/internal/pipeline"
)

func TestMySQLPostProduction(t *testing.T) {
	f := newProductionFixtureFor(t, 5000, "post-studio")
	ctx := t.Context()
	editor := f.provision("post-studio", "editor", "subtitle-editor")
	viewer := f.provision("post-studio", "viewer", "release-viewer")
	outsider := f.provision("outside", "viewer", "post-outsider")
	fixtureJSON[catalog.Rundown](f, "PUT", f.base+"/rundown", f.owner,
		catalog.RundownChange{Expected: f.production.RundownRev, Items: []catalog.RundownItem{
			{ID: "SLATE", Title: "Synthetic studio", Slot: "CONT", Kind: "slate", Out: 2250},
		}}, "", 200)
	control := f.control(f.owner, 0, 60)
	fixtureJSON[catalog.Production](f, "POST", f.base+"/start", f.owner,
		map[string]uint64{"expected_control_epoch": control.ControlEpoch}, "", 202)
	faultDB, err := sql.Open("mysql", os.Getenv("MEDIA_STREAM_TEST_PRODUCTION_DSN"))
	must(t, err)
	defer faultDB.Close()
	// Advance only the test clock. The renderer still writes and verifies all original frames.
	_, err = faultDB.ExecContext(ctx, "UPDATE productions SET started_at=TIMESTAMPADD(SECOND,-91,started_at) WHERE id=?", f.production.ID)
	must(t, err)
	archived := f.waitProduction(func(p catalog.Production) bool { return p.State == "sealed" }, 95*time.Second)
	if archived.Frame != 2250 {
		t.Fatalf("short programme: %+v", archived)
	}

	pin := func() catalog.PostSource {
		return fixtureJSON[catalog.PostSource](f, "POST", f.base+"/post/sources", editor,
			map[string]string{"track": "720p", "audio_track": "programme-mix"}, "", 201)
	}
	source := pin()
	if source.Duration != 90000 || source.Recording != archived.Output || source.AsRunRevision != archived.AsRunRev ||
		source.Audio != "programme-mix" || len(source.Gaps) != 0 || pin().ID != source.ID {
		t.Fatalf("invalid source snapshot: %+v", source)
	}
	base := "/api/post/sources/" + source.ID
	f.expect("GET", base, outsider, nil, nil, 403)
	importFile := func(language, content string) catalog.PostTranscript {
		return fixtureDecode[catalog.PostTranscript](t, f.expect("POST", base+"/import?language="+language+"&expected_revision=0",
			editor, strings.NewReader(content), nil, 201))
	}
	zhBody := "WEBVTT\n\n00:00:23.000 --> 00:00:26.000\n欢迎来到演播室\n"
	zh := importFile("zh", zhBody)
	if importFile("zh", zhBody).ID != zh.ID {
		t.Fatal("same language and file created another version")
	}
	en := importFile("en", "1\r\n00:00:23,000 --> 00:00:26,000\r\nWelcome to the studio\r\n")
	zh = fixtureJSON[catalog.PostTranscript](f, "POST", base+"/transcripts", editor, catalog.PostTranscriptInput{
		Language: "zh", Expected: zh.Revision, Cues: []catalog.PostCue{{From: 23000, To: 26000, Text: "欢迎来到直播工作室"}},
	}, "", 201)
	fixtureJSON[map[string]any](f, "POST", base+"/transcripts", editor, catalog.PostTranscriptInput{
		Language: "zh", Expected: zh.Revision, Cues: []catalog.PostCue{{From: 23000, To: 26000, Text: "first"}, {From: 24000, To: 27000, Text: "overlap"}},
	}, "", 422)
	t.Logf("MED-01 original recording=%s source=%s transcript zh r%d timestamp=%d", source.Recording, source.Digest, zh.Revision, zh.Cues[0].From)

	const node = "post-fixture"
	must(t, f.db.RegisterNode(ctx, node, 1, true))
	newWorker := func() *pipeline.Worker {
		return &pipeline.Worker{Catalog: f.db, Files: f.files, FFmpeg: f.ff, Node: node, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			PostProcessor: media.PostProcessor{Path: os.Getenv("MEDIA_STREAM_TEST_POST_PROCESSOR"), Model: os.Getenv("MEDIA_STREAM_TEST_POST_MODEL")}}
	}
	queue := func(spec catalog.PostJobSpec) catalog.PostJob {
		return fixtureJSON[catalog.PostJob](f, "POST", base+"/jobs", editor, spec, "", 202)
	}
	read := func(id string) catalog.PostJob {
		return fixtureJSON[catalog.PostJob](f, "GET", base+"/jobs/"+id, editor, nil, "", 200)
	}
	release := func(job catalog.PostJob, edition, scope string) catalog.PostRelease {
		return fixtureJSON[catalog.PostRelease](f, "POST", base+"/releases", editor,
			catalog.PostReleaseInput{Job: job.ID, Scope: scope, Edition: edition}, "", 201)
	}
	review := func(item catalog.PostRelease, action, token string, status int) catalog.PostRelease {
		return fixtureJSON[catalog.PostRelease](f, "POST", base+"/releases/"+item.ID+"/"+action, token,
			map[string]uint64{"revision": item.Revision}, "", status)
	}
	mediaPath := func(item catalog.PostRelease) string { return "/media/post/" + item.ID + "/" }
	worker := newWorker()
	if processor := worker.PostProcessor; processor.Path != "" {
		transcription := catalog.PostJobSpec{Kind: "transcribe", From: 20000, To: 32000, Language: "fr", Model: processor.Model}
		queued := queue(transcription)
		must(t, worker.Step(ctx))
		done := read(queued.ID)
		if done.State != "ready" || done.Transcript == "" || queue(transcription).ID != done.ID {
			t.Fatalf("processor did not return a reusable result: %+v", done)
		}
		result := fixtureJSON[catalog.PostTranscript](f, "GET", base+"/transcripts/"+done.Transcript, editor, nil, "", 200)
		if result.SourceVersion != processor.Model || len(result.Cues) != 1 || result.Cues[0].From != 23000 ||
			result.Cues[0].To != 26000 || len(result.Review) != 1 || result.Review[0].Reason != "low_confidence" {
			t.Fatalf("processor timestamp or review evidence changed: %+v", result)
		}
		t.Logf("processed selected WAV interval with pinned model %s; low-confidence cue is marked for review", processor.Model)
	}
	baselineSpec := catalog.PostJobSpec{Kind: "clip", From: 20000, To: 32000, Captions: []string{zh.ID}}
	baseline := queue(baselineSpec)
	must(t, worker.Step(ctx))
	previous := release(read(baseline.ID), "highlights", "public")
	review(previous, "publish", f.owner, 200)

	spec := baselineSpec
	spec.Captions = []string{zh.ID, en.ID}
	job := queue(spec)
	var original []byte
	must(t, faultDB.QueryRowContext(ctx, "SELECT cues FROM post_transcripts WHERE id=?", en.ID).Scan(&original))
	_, err = faultDB.ExecContext(ctx, "UPDATE post_transcripts SET cues=JSON_ARRAY(JSON_OBJECT('start_ms',23000,'end_ms',26000,'text',?)) WHERE id=?",
		"broken\n\nsubtitle", en.ID)
	must(t, err)
	must(t, worker.Step(ctx))
	failed := read(job.ID)
	if failed.State != "failed" || failed.Failure != "subtitle_export_failed" || len(failed.Artifacts) != 0 {
		t.Fatalf("invalid failure result: %+v", failed)
	}
	f.expect("GET", mediaPath(previous)+"video.mp4", "", nil, nil, 200)
	_, err = faultDB.ExecContext(ctx, "UPDATE post_transcripts SET cues=? WHERE id=?", original, en.ID)
	must(t, err)
	fixtureJSON[catalog.PostJob](f, "POST", base+"/jobs/"+job.ID+"/retry", editor, nil, "", 202)
	lease, err := f.db.ClaimPostJob(ctx, node)
	must(t, err)
	if lease == nil || lease.ID != job.ID || lease.Attempt != 2 {
		t.Fatalf("could not simulate stopped worker: %+v", lease)
	}
	_, err = faultDB.ExecContext(ctx, "UPDATE post_jobs SET lease_until=TIMESTAMPADD(SECOND,-1,UTC_TIMESTAMP(6)) WHERE id=?", job.ID)
	must(t, err)
	must(t, newWorker().Step(ctx))
	finished := read(job.ID)
	if finished.State != "ready" || finished.Attempt != 3 || len(finished.Artifacts) != 3 || queue(spec).ID != job.ID {
		t.Fatalf("recovery lost stable job or generated duplicate output: %+v", finished)
	}
	current := release(finished, "highlights", "public")
	f.expect("GET", mediaPath(current)+"en.vtt", "", nil, nil, 404)
	review(current, "publish", editor, 403)
	artifacts, err := f.db.PostArtifacts(ctx, job.ID)
	must(t, err)
	path, err := f.files.Path(artifacts[0].Blob, true)
	must(t, err)
	must(t, os.Rename(path, path+".paused"))
	review(current, "publish", f.owner, 409)
	f.expect("GET", mediaPath(previous)+"video.mp4", "", nil, nil, 200)
	must(t, os.Rename(path+".paused", path))
	review(current, "publish", f.owner, 200)
	f.expect("GET", mediaPath(previous)+"video.mp4", "", nil, nil, 404)
	for _, artifact := range finished.Artifacts {
		data := f.expect("GET", mediaPath(current)+artifact.Name, "", nil, nil, 200)
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != artifact.Digest {
			t.Fatalf("published bytes changed for %s", artifact.Name)
		}
		if artifact.Name == "video.mp4" {
			local := filepath.Join(f.work, "highlights.mp4")
			must(t, os.WriteFile(local, data, 0600))
			probe, err := exec.CommandContext(ctx, f.ff.ProbePath, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", local).Output()
			must(t, err)
			if strings.TrimSpace(string(probe)) != "12.000000" {
				t.Fatalf("unexpected clip duration %s", probe)
			}
		} else if !bytes.Contains(data, []byte("00:00:03.000 --> 00:00:06.000")) {
			t.Fatalf("bad rebased subtitles for %s: %s", artifact.Name, data)
		}
	}
	t.Log("MED-02/03 ffprobe 12.000000s, zh/en 3–6s, failed subtitle publication left prior release, expired worker lease recovered once")

	parts, err := f.db.PostParts(ctx, source.ID, 25000, 30000)
	must(t, err)
	if len(parts) != 1 {
		t.Fatalf("expected the 25–30 second part, got %d", len(parts))
	}
	missingPath, err := f.files.Path(parts[0].Blob, true)
	must(t, err)
	must(t, os.Rename(missingPath, missingPath+".paused"))
	gapped := pin()
	must(t, os.Rename(missingPath+".paused", missingPath))
	gap := fixtureJSON[struct{ Gaps []catalog.PostGap }](f, "POST", "/api/post/sources/"+gapped.ID+"/jobs", editor,
		catalog.PostJobSpec{Kind: "clip", From: 20000, To: 32000}, "", 409)
	if len(gap.Gaps) != 1 || gap.Gaps[0].From != 25000 || gap.Gaps[0].To != 30000 {
		t.Fatalf("MED-04 wrong gap response: %+v", gap)
	}

	replayJob := queue(catalog.PostJobSpec{Kind: "replay", From: 0, To: 90000, Captions: spec.Captions})
	must(t, worker.Step(ctx))
	replay := release(read(replayJob.ID), "full-replay", "restricted")
	review(replay, "publish", f.owner, 200)
	f.expect("GET", mediaPath(replay)+"index.m3u8", "", nil, nil, 403)
	f.expect("GET", mediaPath(replay)+"parts/0.ts", outsider, nil, nil, 403)
	playlist := f.expect("GET", mediaPath(replay)+"index.m3u8", viewer, nil, nil, 200)
	if bytes.Count(playlist, []byte("#EXTINF:5.000,")) != 18 {
		t.Fatalf("full replay lost timing: %s", playlist)
	}
	for seq := 0; seq < 18; seq++ {
		original := f.expect("GET", fmt.Sprintf("/media/vod/%s/parts/720p/%d.ts", archived.Output, seq), viewer, nil, nil, 200)
		actual := f.expect("GET", mediaPath(replay)+fmt.Sprintf("parts/%d.ts", seq), viewer, nil, nil, 200)
		if !bytes.Equal(original, actual) {
			t.Fatalf("full replay changed source bytes at fragment %d", seq)
		}
	}
	if script := os.Getenv("MEDIA_STREAM_TEST_POST_BROWSER"); script != "" {
		command := exec.CommandContext(ctx, "node", script)
		command.Env = append(os.Environ(), "POST_ORIGIN="+f.server.URL, "POST_PRODUCTION="+f.production.ID,
			"POST_EDITOR="+editor, "POST_VIEWER="+viewer, "POST_CLIP="+current.ID, "POST_REPLAY="+replay.ID, "POST_SOURCE="+source.ID)
		output, err := command.CombinedOutput()
		if err != nil {
			safe := strings.NewReplacer(editor, "[editor credential]", viewer, "[viewer credential]").Replace(string(output))
			t.Fatalf("post-production browser: %v\n%s", err, safe)
		}
		t.Log(strings.TrimSpace(string(output)))
	}
	review(replay, "withdraw", f.owner, 200)
	f.expect("GET", mediaPath(replay)+"parts/0.ts", viewer, nil, nil, 404)
	f.expect("GET", mediaPath(replay)+"zh.vtt", viewer, nil, nil, 404)
	t.Log("MED-04/05/06 rejected [25000,30000] gap, viewer scope checked per fragment, compared all 18 original fragments, withdrawn URLs blocked")
	if dir := os.Getenv("MEDIA_STREAM_TEST_POST_EVIDENCE"); dir != "" {
		out, err := json.MarshalIndent(map[string]any{"source": source, "zh": zh, "en": en, "job": finished,
			"gaps": gap.Gaps, "clip_duration_seconds": 12, "original_replay_parts": 18, "withdraw_status": 404}, "", "  ")
		must(t, err)
		must(t, os.WriteFile(filepath.Join(dir, "case-results.json"), out, 0644))
	}
}
