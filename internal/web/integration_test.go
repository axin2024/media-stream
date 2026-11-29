package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
	"github.com/axin2024/media-stream/internal/pipeline"
)

type testClient struct {
	t       *testing.T
	handler http.Handler
}

func (c testClient) request(method, path, token string, input io.Reader, headers map[string]string, want int) *httptest.ResponseRecorder {
	c.t.Helper()
	request := httptest.NewRequest(method, path, input)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	if response.Code != want {
		c.t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, want, response.Body.String())
	}
	return response
}

func jsonInput(t *testing.T, value any) io.Reader {
	t.Helper()
	buf, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf)
}

func parsed[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestMySQLFFmpegHTTPPlaybackAndClip(t *testing.T) {
	dsn, executable := os.Getenv("MEDIA_STREAM_TEST_HTTP_DSN"), os.Getenv("MEDIA_STREAM_TEST_FFMPEG")
	if dsn == "" || executable == "" {
		t.Skip("set MEDIA_STREAM_TEST_HTTP_DSN and MEDIA_STREAM_TEST_FFMPEG")
	}
	ctx := t.Context()
	must(t, catalog.Migrate(dsn, 0))
	db, err := catalog.Open(ctx, dsn, []byte("test-use-only-signing-key-32-bytes"))
	must(t, err)
	defer db.Close()
	storage, err := media.OpenFiles(t.TempDir())
	must(t, err)
	defer storage.Close()
	probe := "ffprobe"
	if strings.EqualFold(filepath.Ext(executable), ".exe") {
		probe += ".exe"
	}
	ffmpeg := media.FFmpeg{Path: executable, ProbePath: filepath.Join(filepath.Dir(executable), probe), Threads: 1}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	server := &Server{DB: db, Files: storage, FFmpeg: ffmpeg, Log: logger, IngestSlots: make(chan struct{}, 2)}
	client := testClient{t, server.Handler()}
	worker := &pipeline.Worker{Catalog: db, Files: storage, FFmpeg: ffmpeg, Log: logger, Node: "fixture-node"}
	must(t, db.RegisterNode(ctx, worker.Node, 1, true))
	provision := func(tenant, role string) string {
		value, err := db.Provision(ctx, tenant, role, role, "", time.Now().Add(time.Hour))
		must(t, err)
		return value.Secret
	}
	owner, viewer, editor, outsider := provision("studio", "owner"), provision("studio", "viewer"), provision("studio", "editor"), provision("other", "viewer")
	if script := os.Getenv("MEDIA_STREAM_TEST_GRANTS_BROWSER"); script != "" {
		verifyStudioBrowser(t, client, script, "MEDIA_GRANTS_OWNER="+owner, "MEDIA_GRANTS_VIEWER="+viewer)
	}
	client.request("GET", "/", "", nil, nil, 200)
	client.request("GET", "/assets/hls.min.js", "", nil, nil, 200)
	cookie := client.request("POST", "/api/playback-cookie", viewer, nil, nil, 204).Header().Get("Set-Cookie")
	if !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Strict") || strings.Contains(cookie, "Secure") {
		t.Fatalf("unexpected playback cookie policy: %s", cookie)
	}
	client.request("POST", "/api/channels", viewer, jsonInput(t, catalog.Channel{Key: "main"}), nil, 403)
	client.request("POST", "/api/channels", owner, jsonInput(t, catalog.Channel{
		Key: "main", Title: "Acceptance studio", From: time.Now().Add(-time.Minute), Until: time.Now().Add(time.Hour)}), nil, 201)
	open := catalog.Opening{Preset: "standard", SegmentMS: 1_000, ExpiresIn: 900, BackupZeroMS: 15_000}
	opened := parsed[catalog.Opened](t, client.request("POST", "/api/channels/main/sessions", owner, jsonInput(t, open),
		map[string]string{"Idempotency-Key": "opening-1"}, 201))
	id := opened.Session.ID
	primary, backup := opened.Inputs["primary"].Secret, opened.Inputs["backup"].Secret
	base := "/api/sessions/" + id
	origin := "/media/live/" + id
	client.request("GET", origin+"/index.m3u8", outsider, nil, nil, 404)
	client.request("GET", origin+"/index.m3u8", primary, nil, nil, 404)
	client.request("PUT", base+"/input", viewer, bytes.NewReader([]byte("malformed")), nil, 403)
	client.request("GET", origin+"/index.m3u8", viewer, nil, nil, 503)
	client.request("GET", "/api/recordings/"+id+"?include_active=1", owner, nil, nil, 404)
	dir := t.TempDir()
	assertSource := filepath.Join(dir, "source.mp4")
	must(t, ffmpeg.Sample(ctx, assertSource, 4, 320, 180))
	must(t, ffmpeg.Partition(ctx, assertSource, dir, 1_000, true))
	mediaAt := func(n int) []byte {
		content, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("part-%08d.ts", n)))
		must(t, err)
		return content
	}
	push := func(secret string, index int, at int) {
		client.request("PUT", base+"/input", secret, bytes.NewReader(mediaAt(index)),
			map[string]string{"X-Source-Time-Ms": fmt.Sprint(at), "X-Source-Duration-Ms": "1000"}, 200)
	}
	client.request("PUT", base+"/input", primary, strings.NewReader("invalid mpeg ts"),
		map[string]string{"X-Source-Time-Ms": "0", "X-Source-Duration-Ms": "1000"}, 400)
	push(primary, 0, 0)
	push(backup, 0, 15_000)
	inputState := func(token string) catalog.Session {
		return parsed[catalog.Session](t, client.request("GET", base, token, nil, nil, 200))
	}
	checkInput := func(input catalog.LiveInput, source string, generation uint64, videoMS int64, lost bool) {
		t.Helper()
		if input.Source != source || input.Generation != generation || input.ReceivedAt == nil ||
			input.LastVideoMS == nil || *input.LastVideoMS != videoMS || (input.LostAt != nil) != lost {
			t.Fatalf("unexpected %s monitor %+v, expected last frame %d ms", source, input, videoMS)
		}
	}
	initialInputs := inputState(owner).Inputs
	if len(initialInputs) != 2 || len(inputState(viewer).Inputs) != 0 {
		t.Fatal("expected separate primary and backup frames for the owner only")
	}
	checkInput(initialInputs[0], "primary", 1, 960, false)
	checkInput(initialInputs[1], "backup", 1, 15_960, false)
	must(t, db.Schedule(ctx, id))
	operator := provision("studio", "operator")
	const monitor = "lease-monitor"
	must(t, db.RegisterNode(ctx, monitor, 1, true))
	must(t, db.RegisterNode(ctx, "disabled-node", 2, false))
	lease, err := db.Claim(ctx, monitor)
	must(t, err)
	if lease == nil || lease.Session != id {
		t.Fatal("expected the registered node to claim the live transcode job")
	}
	client.request("GET", "/api/ops/nodes", owner, nil, nil, 403)
	checkNode := func(active, expired int) {
		t.Helper()
		nodes := parsed[[]catalog.Node](t, client.request("GET", "/api/ops/nodes", operator, nil, nil, 200))
		for _, node := range nodes {
			if node.ID == monitor {
				if !node.Enabled || node.Slots != 1 || node.TranscodeLeases != active || node.EditLeases != 0 || node.ExpiredLeases != expired {
					t.Fatalf("unexpected lease snapshot: %+v", node)
				}
				return
			}
		}
		t.Fatal("claimed node missing from the operations list")
	}
	checkNode(1, 0)
	nodesBrowser := os.Getenv("MEDIA_STREAM_TEST_NODES_BROWSER")
	if nodesBrowser != "" {
		verifyStudioBrowser(t, client, nodesBrowser, "MEDIA_NODES_OPERATOR="+operator, "MEDIA_NODES_PHASE=active")
	}
	leaseDB, err := sql.Open("mysql", dsn)
	must(t, err)
	defer leaseDB.Close()
	expiration, err := leaseDB.ExecContext(ctx, `UPDATE transcode_jobs SET lease_until=UTC_TIMESTAMP(6) WHERE id=? AND node=? AND state='running'`, lease.ID, monitor)
	must(t, err)
	changed, err := expiration.RowsAffected()
	must(t, err)
	if changed != 1 {
		t.Fatal("the test lease did not expire")
	}
	checkNode(0, 1)
	if nodesBrowser != "" {
		verifyStudioBrowser(t, client, nodesBrowser, "MEDIA_NODES_OPERATOR="+operator, "MEDIA_NODES_PHASE=expired")
	}
	must(t, worker.Step(ctx))
	checkNode(0, 0)
	capturePath := "/api/recordings/" + id
	client.request("GET", capturePath, owner, nil, nil, 404)
	client.request("GET", capturePath+"?include_active=1", viewer, nil, nil, 404)
	client.request("GET", capturePath+"?include_active=1", outsider, nil, nil, 404)
	capture := parsed[catalog.Recording](t, client.request("GET", capturePath+"?include_active=1", editor, nil, nil, 200))
	if capture.ID != id || capture.State != "capturing" || capture.DurationMS != 1000 {
		t.Fatalf("unexpected active recording: %+v", capture)
	}
	master := client.request("GET", origin+"/index.m3u8", viewer, nil, nil, 200).Body.String()
	if !strings.Contains(master, "360p.m3u8") || !strings.Contains(master, "720p.m3u8") {
		t.Fatalf("incomplete master ladder: %s", master)
	}
	part := client.request("GET", origin+"/parts/720p/0.ts", viewer, nil, map[string]string{"Range": "bytes=0-187"}, 206)
	if part.Body.Len() != 188 || part.Body.Bytes()[0] != 0x47 {
		t.Fatal("wrong MPEG-TS range")
	}
	push(backup, 1, 16_000)
	client.request("POST", base+"/input-lost", primary, nil, nil, 204)
	must(t, db.Schedule(ctx, id))
	must(t, worker.Step(ctx))
	continued := client.request("GET", origin+"/360p.m3u8", viewer, nil, nil, 200).Body.String()
	if !strings.Contains(continued, "#EXT-X-DISCONTINUITY\n") || !strings.Contains(continued, "parts/360p/1.ts") {
		t.Fatalf("manifest missing source boundary: %s", continued)
	}
	switched := inputState(owner)
	if switched.ActiveSource != "backup" || len(switched.Inputs) != 2 {
		t.Fatalf("input monitor did not follow the switch: %+v", switched)
	}
	checkInput(switched.Inputs[0], "primary", 1, 960, true)
	checkInput(switched.Inputs[1], "backup", 1, 16_960, false)
	if script := os.Getenv("MEDIA_STREAM_TEST_INPUT_MONITOR_BROWSER"); script != "" {
		verifyStudioBrowser(t, client, script, "MEDIA_INPUT_MONITOR_OWNER="+owner, "MEDIA_INPUT_MONITOR_VIEWER="+viewer)
	}
	client.request("POST", base+"/inputs/primary/rotate", owner, jsonInput(t, catalog.Rotation{Generation: 1, ExpiresIn: 900}),
		map[string]string{"Idempotency-Key": "rotate-input-monitor"}, 200)
	rotated := inputState(owner).Inputs
	if len(rotated) != 2 || rotated[0].Generation != 2 || rotated[0].LastVideoMS != nil || rotated[0].ReceivedAt != nil || rotated[0].LostAt != nil {
		t.Fatalf("new primary generation retained the old input measurements: %+v", rotated)
	}
	checkInput(rotated[1], "backup", 1, 16_960, false)
	t.Log("live input monitor: primary 960 ms, backup 15960→16960 ms, switch and primary rotation verified")
	push(backup, 2, 17_000)
	must(t, db.Schedule(ctx, id))
	worker.ExcludedTracks = map[string]bool{"720p": true}
	must(t, worker.Step(ctx))
	master = client.request("GET", origin+"/index.m3u8", viewer, nil, nil, 200).Body.String()
	if strings.Contains(master, "720p.m3u8") || !strings.Contains(master, "360p.m3u8") {
		t.Fatalf("degraded ladder wrong: %s", master)
	}
	high, err := db.ReadSegment(ctx, id, "720p", 1)
	must(t, err)
	must(t, storage.Remove(high.Blob.Key))
	client.request("GET", origin+"/parts/720p/1.ts", viewer, nil, nil, 404)
	client.request("GET", origin+"/index.m3u8", viewer, nil, nil, 200)
	client.request("POST", base+"/end", owner, nil, nil, 202)
	must(t, db.Schedule(ctx, id))
	client.request("POST", base+"/end", owner, nil, nil, 202)
	rec := parsed[catalog.Recording](t, client.request("GET", "/api/recordings/"+id, viewer, nil, nil, 200))
	if rec.DurationMS != 3_000 || rec.State != "published" {
		t.Fatalf("bad recording: %+v", rec)
	}
	directoryRec := parsed[catalog.Recording](t, client.request("GET", capturePath+"?include_active=1", editor, nil, nil, 200))
	if directoryRec.ID != capture.ID || directoryRec.State != "published" || !directoryRec.CreatedAt.Equal(capture.CreatedAt) {
		t.Fatalf("recording directory changed identity or order at archive: %+v", directoryRec)
	}
	vod := "/media/vod/" + id
	manifest := client.request("GET", vod+"/360p.m3u8", viewer, nil, nil, 200).Body.String()
	if !strings.Contains(manifest, "#EXT-X-ENDLIST") || strings.Count(manifest, "#EXTINF:") != 3 {
		t.Fatalf("bad VOD index: %s", manifest)
	}
	caption := parsed[catalog.Caption](t, client.request("POST", "/api/recordings/"+id+"/captions/en", editor,
		strings.NewReader("WEBVTT\n\n00:00:00.700 --> 00:00:01.800\nSwitch\n\n00:00:02.000 --> 00:00:03.000\nEnd\n"),
		map[string]string{"Idempotency-Key": "sub-1"}, 201))
	master = client.request("GET", vod+"/index.m3u8", viewer, nil, nil, 200).Body.String()
	if !strings.Contains(master, "captions/"+caption.ID+".m3u8") {
		t.Fatalf("missing subtitle group: %s", master)
	}
	client.request("GET", vod+"/captions/"+caption.ID+".vtt", viewer, nil, nil, 200)
	previewURL := "/api/recordings/" + rec.ID + "/captions/" + caption.ID + "/preview"
	previewQuery := "?from_ms=800&to_ms=2400"
	client.request("GET", previewURL+previewQuery, viewer, nil, nil, 403)
	client.request("GET", previewURL+previewQuery, provision("other", "editor"), nil, nil, 404)
	client.request("GET", previewURL+"?from_ms=800&to_ms=3001", editor, nil, nil, 400)
	preview := parsed[[]media.Cue](t, client.request("GET", previewURL+previewQuery, editor, nil, nil, 200))
	wantCues := []media.Cue{{Start: 0, End: 1000, Text: "Switch"}, {Start: 1200, End: 1600, Text: "End"}}
	if !slices.Equal(preview, wantCues) {
		t.Fatalf("unexpected caption preview: %+v", preview)
	}
	emptyCues := parsed[[]media.Cue](t, client.request("GET", previewURL+"?from_ms=1800&to_ms=2000", editor, nil, nil, 200))
	if emptyCues == nil || len(emptyCues) != 0 {
		t.Fatalf("expected an empty cue list at adjacent boundaries: %+v", emptyCues)
	}
	if script := os.Getenv("MEDIA_STREAM_TEST_CLIP_BROWSER"); script != "" {
		verifyStudioBrowser(t, client, script, "MEDIA_CLIP_EDITOR="+editor,
			"MEDIA_CLIP_RECORDING="+rec.ID, "MEDIA_CLIP_TRACK="+caption.ID)
	}
	verifyRenditionQuality(t, client, dsn, id, rec.ID, owner, viewer, outsider)
	if script := os.Getenv("MEDIA_STREAM_TEST_PLAYBACK_BROWSER"); script != "" {
		verifyPlaybackStates(t, client, db, dsn, owner, rec.ID, script)
	}
	if script := os.Getenv("MEDIA_STREAM_TEST_RECORDING_DIRECTORY_BROWSER"); script != "" {
		openDirectoryExample := func(key, title string) catalog.Opened {
			client.request("POST", "/api/channels", owner, jsonInput(t, catalog.Channel{
				Key: key, Title: title, From: time.Now().Add(-time.Minute), Until: time.Now().Add(time.Hour),
			}), nil, 201)
			return parsed[catalog.Opened](t, client.request("POST", "/api/channels/"+key+"/sessions", owner, jsonInput(t, open),
				map[string]string{"Idempotency-Key": "opening-" + key}, 201))
		}
		empty := openDirectoryExample("no-input", "Empty archive")
		client.request("POST", "/api/sessions/"+empty.Session.ID+"/end", owner, nil, nil, 202)
		must(t, db.Schedule(ctx, empty.Session.ID))
		active := openDirectoryExample("current", "Current studio")
		activeBase := "/api/sessions/" + active.Session.ID
		client.request("PUT", activeBase+"/input", active.Inputs["primary"].Secret, bytes.NewReader(mediaAt(0)),
			map[string]string{"X-Source-Time-Ms": "0", "X-Source-Duration-Ms": "1000"}, 200)
		must(t, db.Schedule(ctx, active.Session.ID))
		must(t, worker.Step(ctx))
		verifyRecordingDirectory(t, client, script, editor, viewer, active.Session.ID, func() {
			client.request("POST", activeBase+"/end", owner, nil, nil, 202)
			must(t, db.Schedule(ctx, active.Session.ID))
		})
	}
	request := catalog.EditRequest{Revision: rec.Revision, FromMS: 800, ToMS: 2_400, Caption: caption.ID}
	headers := map[string]string{"Idempotency-Key": "edit-1"}
	edit := parsed[catalog.Edit](t, client.request("POST", "/api/recordings/"+id+"/edits", editor, jsonInput(t, request), headers, 202))
	replay := parsed[catalog.Edit](t, client.request("POST", "/api/recordings/"+id+"/edits", editor, jsonInput(t, request), headers, 202))
	if edit.ID != replay.ID {
		t.Fatalf("edit replay differs: %q %q", edit.ID, replay.ID)
	}
	must(t, worker.Step(ctx))
	result := parsed[catalog.Edit](t, client.request("GET", "/api/edits/"+edit.ID, editor, nil, nil, 200))
	if result.State != "published" || result.ActualFrom == nil || *result.ActualFrom != request.FromMS || *result.ActualTo != request.ToMS {
		t.Fatalf("clip not delivered: %+v", result)
	}
	clip := "/media/clip/" + edit.ID
	content := client.request("GET", clip+"/video.mp4", "", nil, map[string]string{"Cookie": strings.Split(cookie, ";")[0]}, 200)
	if !bytes.Contains(content.Body.Bytes()[:32], []byte("ftyp")) {
		t.Fatal("expected MP4 header")
	}
	subtitles := client.request("GET", clip+"/subtitles.vtt", viewer, nil, nil, 200).Body.String()
	if !strings.Contains(subtitles, "00:00:00.000 --> 00:00:01.000") ||
		!strings.Contains(subtitles, "00:00:01.200 --> 00:00:01.600") {
		t.Fatalf("incorrect trimmed subtitles: %s", subtitles)
	}
	delivered, err := media.ParseVTT([]byte(subtitles))
	must(t, err)
	if !slices.Equal(delivered, preview) {
		t.Fatalf("preview and delivered captions differ: %+v versus %+v", preview, delivered)
	}
	const batchPath = "/api/visibility-batches/live-replay-removal"
	requestBatch := catalog.VisibilityBatchRequest{Hide: true, Targets: []catalog.VisibilityTarget{
		{ID: rec.ID, Revision: rec.Revision},
		{ID: "ffffffffffffffffffffffff", Revision: 1},
	}}
	client.request("PUT", batchPath, viewer, jsonInput(t, requestBatch), nil, 403)
	prepared := parsed[catalog.VisibilityBatch](t, client.request("PUT", batchPath, editor, jsonInput(t, requestBatch), nil, 200))
	if prepared.State != "prepared" || len(prepared.Items) != 2 {
		t.Fatalf("unexpected recording batch: %+v", prepared)
	}
	client.request("GET", batchPath, provision("other", "editor"), nil, nil, 404)
	client.request("GET", batchPath, owner, nil, nil, 404)
	client.request("GET", vod+"/index.m3u8", viewer, nil, nil, 200)
	// Discard a successful execute response and query by the original key.
	client.request("POST", batchPath+"/execute", editor, nil, nil, 200)
	saved := parsed[catalog.VisibilityBatch](t, client.request("GET", batchPath, editor, nil, nil, 200))
	repeated := parsed[catalog.VisibilityBatch](t, client.request("POST", batchPath+"/execute", editor, nil, nil, 200))
	if saved.State != "completed" || repeated.ID != saved.ID || saved.Processed != 2 || repeated.Processed != 2 ||
		saved.Items[0].State != "applied" || saved.Items[0].AppliedRevision == nil || *saved.Items[0].AppliedRevision != rec.Revision+1 ||
		saved.Items[1].State != "rejected" || saved.Items[1].Reason == nil || *saved.Items[1].Reason != "not_found" {
		t.Fatalf("wrong media visibility receipts: %+v / %+v", saved, repeated)
	}
	client.request("GET", vod+"/index.m3u8", viewer, nil, nil, 404)
	client.request("GET", clip+"/video.mp4", viewer, nil, nil, 200)
	client.request("GET", previewURL+previewQuery, editor, nil, nil, 404)
	client.request("GET", clip+"/video.mp4", outsider, nil, nil, 404)
	measurements := parsed[catalog.Measurements](t, client.request("GET", base+"/quality", owner, nil, nil, 200))
	if measurements.Switches != 1 || measurements.EgressBytes == 0 || measurements.EgressErrors < 2 {
		t.Fatalf("unexpected playback measurements: %+v", measurements)
	}
	t.Logf("live→backup→VOD→MP4 with two cue trims, %d bytes served, %d origin errors",
		measurements.EgressBytes, measurements.EgressErrors)
}

func verifyRenditionQuality(t *testing.T, client testClient, dsn, session, recording, owner, viewer, outsider string) {
	t.Helper()
	route := "/api/sessions/" + session + "/quality"
	post := func(token string, signal catalog.QoE, want int) *httptest.ResponseRecorder {
		return client.request("POST", route, token, jsonInput(t, signal), nil, want)
	}
	start := catalog.QoE{Device: "fixture", Key: "quality-start", Kind: "startup", VideoHeight: 360}
	if parsed[map[string]bool](t, post(viewer, start, 200))["replay"] ||
		!parsed[map[string]bool](t, post(viewer, start, 200))["replay"] {
		t.Fatal("playback signal idempotency receipt did not match the retry")
	}
	conflict := start
	conflict.VideoHeight = 720
	post(viewer, conflict, 409)
	post(outsider, catalog.QoE{Device: "fixture", Key: "unauthorized", Kind: "startup", VideoHeight: 360}, 404)
	post(viewer, catalog.QoE{Device: "fixture", Key: "quality-stall", Kind: "stall", Duration: 137, VideoHeight: 360}, 200)
	post(viewer, catalog.QoE{Device: "fixture", Key: "quality-error", Kind: "error"}, 200)
	post(viewer, catalog.QoE{Device: "fixture", Key: "old-start", Kind: "startup", Duration: 250, VideoHeight: 720}, 200)
	post(viewer, catalog.QoE{Device: "fixture", Key: "heartbeat", Kind: "heartbeat", VideoHeight: 720}, 200)
	post(viewer, catalog.QoE{Device: "fixture", Key: "bad-height", Kind: "startup", VideoHeight: 4_321}, 400)
	conn, err := sql.Open("mysql", dsn)
	must(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(t.Context(), `UPDATE qoe_events SET recorded_at=UTC_TIMESTAMP(6)-INTERVAL 16 MINUTE
		WHERE session_id=? AND event_key='old-start'`, session)
	must(t, err)
	client.request("GET", route, viewer, nil, nil, 403)
	value := parsed[catalog.Measurements](t, client.request("GET", route, owner, nil, nil, 200))
	window := value.Playback
	want := []catalog.RenditionQoE{
		{PlayerErrors: 1},
		{VideoHeight: 360, Starts: 1, Stalls: 1, StalledMS: 137},
		{VideoHeight: 720},
	}
	if window.Until.Sub(window.From) != 15*time.Minute || len(window.Renditions) != len(want) ||
		value.Starts != 2 || value.StartupMS != 250 || value.Stalls != 1 || value.PlayerErrors != 1 {
		t.Fatalf("unexpected sampling window or lifetime totals: %+v", value)
	}
	for i, rendition := range window.Renditions {
		if rendition != want[i] {
			t.Fatalf("wrong rendition sample: got %+v, want %+v", rendition, want[i])
		}
	}
	if script := os.Getenv("MEDIA_STREAM_TEST_QUALITY_BROWSER"); script != "" {
		verifyStudioBrowser(t, client, script, "MEDIA_QUALITY_OWNER="+owner, "MEDIA_QUALITY_RECORDING="+recording)
	}
	t.Log("15-minute rendition window preserves true zero, missing height and omitted older sample; lifetime totals remain intact")
}
