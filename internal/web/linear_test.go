package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/pipeline"
)

const linearAPI = "/api/channels/main/linear"

func TestMySQLLinearPlayout(t *testing.T) {
	f := newProductionFixtureFor(t, 5000, "linear")
	f.client.Timeout = 3 * time.Minute
	ctx := t.Context()
	db, err := sql.Open("mysql", os.Getenv("MEDIA_STREAM_TEST_PRODUCTION_DSN"))
	must(t, err)
	defer db.Close()
	editor := f.provision("linear", "editor", "planner")
	director := f.provision("linear", "director", "director")
	viewer := f.provision("linear", "viewer", "audience")
	blocked := f.provision("linear", "viewer", "away")
	for name, region := range map[string]string{"audience": "CN", "away": "US"} {
		fixtureJSON[any](f, "PUT", "/api/linear/regions/"+name, f.owner, map[string]string{"region": region}, "", 200)
	}
	// Render a complete V4 recording, advancing the rehearsal clock while keeping physical frames.
	_, err = db.ExecContext(ctx, "UPDATE channels SET available_from=TIMESTAMPADD(HOUR,-2,UTC_TIMESTAMP()) WHERE tenant='linear'")
	must(t, err)
	fixtureJSON[catalog.Rundown](f, "PUT", f.base+"/rundown", f.owner, catalog.RundownChange{Expected: f.production.RundownRev,
		Items: []catalog.RundownItem{{ID: "SLATE", Title: "Station ident", Slot: "CONT", Kind: "slate", Out: 9000}}}, "", 200)
	control := f.control(f.owner, 0, 60)
	fixtureJSON[catalog.Production](f, "POST", f.base+"/start", f.owner, map[string]uint64{"expected_control_epoch": control.ControlEpoch}, "", 202)
	_, err = db.ExecContext(ctx, "UPDATE productions SET started_at=TIMESTAMPADD(SECOND,-361,started_at) WHERE id=?", f.production.ID)
	must(t, err)
	f.waitProduction(func(p catalog.Production) bool { return p.State == "sealed" }, 8*time.Minute)
	source := fixtureJSON[catalog.PostSource](f, "POST", f.base+"/post/sources", editor, map[string]string{"track": "720p", "audio_track": "programme-mix"}, "", 201)
	if source.Duration != 360000 || len(source.Gaps) != 0 {
		t.Fatalf("bad V4 source duration=%d gaps=%v", source.Duration, source.Gaps)
	}
	base := "/api/post/sources/" + source.ID
	caption := fixtureDecode[catalog.PostTranscript](t, f.expect("POST", base+"/import?language=zh&expected_revision=0", editor, strings.NewReader("WEBVTT\n\n00:00:03.000 --> 00:00:04.000\nStation ident\n"), nil, 201))
	const node = "linear-edit"
	must(t, f.db.RegisterNode(ctx, node, 1, true))
	worker := pipeline.Worker{Catalog: f.db, Files: f.files, FFmpeg: f.ff, Node: node, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	release := func(seconds int, edition string) catalog.PostRelease {
		t.Helper()
		kind := "clip"
		if seconds == 360 {
			kind = "replay"
		}
		job := fixtureJSON[catalog.PostJob](f, "POST", base+"/jobs", editor, catalog.PostJobSpec{Kind: kind, From: 0, To: int64(seconds) * 1000, Captions: []string{caption.ID}}, "", 202)
		must(t, worker.Step(ctx))
		rel := fixtureJSON[catalog.PostRelease](f, "POST", base+"/releases", editor, catalog.PostReleaseInput{Job: job.ID, Scope: "restricted", Edition: edition}, "", 201)
		return fixtureJSON[catalog.PostRelease](f, "POST", base+"/releases/"+rel.ID+"/publish", f.owner, map[string]uint64{"revision": rel.Revision}, "", 200)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	register := func(rel catalog.PostRelease, title string, until time.Time) catalog.Programme {
		t.Helper()
		return fixtureJSON[catalog.Programme](f, "POST", linearAPI+"/programmes", editor, catalog.ProgrammeInput{Request: "register-" + title, Release: rel.ID, Title: title, Regions: []string{"CN"}, From: now.Add(-3 * time.Hour), Until: until, ReplayHours: 24}, "", 201)
	}
	until := now.Add(2 * time.Hour)
	shortRel := release(60, "news")
	first := register(shortRel, "news-60", until)
	big := register(release(360, "magazine"), "magazine-360", until)
	mid := register(release(180, "feature"), "feature-180", until)
	next := register(release(30, "summary"), "summary-30", until)
	adRel := release(10, "announcement")
	ad := register(adRel, "announcement-10", until)
	calendar := func(key string, start time.Time, length int, programmes ...catalog.Programme) catalog.LinearCalendar {
		t.Helper()
		in := catalog.CalendarInput{Request: key, Zone: "Asia/Shanghai", Starts: start, Ends: start.Add(time.Duration(length) * time.Second)}
		at := start
		for _, p := range programmes {
			in.Slots = append(in.Slots, catalog.LinearSlot{Programme: p.ID, Starts: at})
			at = at.Add(time.Duration(p.Duration) * time.Millisecond)
		}
		return fixtureJSON[catalog.LinearCalendar](f, "POST", linearAPI+"/schedules", editor, in, "", 201)
	}
	cpath := func(c catalog.LinearCalendar) string { return linearAPI + "/schedules/" + c.ID }
	approve := func(c catalog.LinearCalendar) catalog.LinearCalendar {
		t.Helper()
		return fixtureJSON[catalog.LinearCalendar](f, "POST", cpath(c)+"/approve", director, map[string]int{"revision": c.Revision}, "", 200)
	}
	report := func(c catalog.LinearCalendar) catalog.AirReport {
		t.Helper()
		return fixtureJSON[catalog.AirReport](f, "GET", cpath(c), director, nil, "", 200)
	}
	edit := func(c catalog.LinearCalendar) catalog.LinearCalendar {
		t.Helper()
		return fixtureJSON[catalog.LinearCalendar](f, "PUT", cpath(c), editor, struct {
			catalog.CalendarInput
			Revision int `json:"revision"`
		}{c.CalendarInput, c.Revision}, "", 200)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	long := calendar("ten-minute", at.Add(time.Hour), 600, big, mid)
	if len(long.Issues) != 1 || long.Issues[0].Kind != "gap" || long.Issues[0].Duration != 60000 {
		t.Fatalf("wrong gap %+v", long.Issues)
	}
	fixtureJSON[any](f, "POST", cpath(long)+"/approve", director, map[string]int{"revision": long.Revision}, "", 409)
	long.Slots = append(long.Slots, catalog.LinearSlot{Programme: first.ID, Starts: long.Starts.Add(9 * time.Minute)})
	long = edit(long)
	if len(long.Issues) != 0 {
		t.Fatal(long.Issues)
	}
	approve(long)
	physical := approve(calendar("broadcast", at.Add(-3*time.Minute), 100, first, next, ad))
	replaced := register(release(65, "news"), "news-65", until)
	if first.Duration != 60000 || replaced.Duration != 65000 || replaced.Release == first.Release || report(physical).Calendar.Slots[0].Programme != first.ID {
		t.Fatal("programme pin changed")
	}
	t.Log("MED5-01/02 independently published 60s and 65s. 360s + 180s returned one blocking 60s gap, cleared by a 60s slot")
	tick := func(node string, at time.Time) { t.Helper(); must(t, f.db.TickPlayout(ctx, node, at)) }
	for n := 0; n <= 100; n += 2 {
		tick("primary", physical.Starts.Add(time.Duration(n)*time.Second))
	}
	result := report(physical)
	if result.Calendar.Status != "finished" || len(result.Segments) != 50 {
		t.Fatalf("physical status=%s segments=%d", result.Calendar.Status, len(result.Segments))
	}
	root := "/media/linear/" + physical.ID + "/"
	play := f.expect("GET", root+"index.m3u8", viewer, nil, nil, 200)
	for i, seg := range result.Segments {
		expected := first.ID
		if i >= 30 {
			expected = next.ID
		}
		if i >= 45 {
			expected = ad.ID
		}
		if seg.Programme != expected || seg.Sequence != i+1 || seg.Duration != 2000 {
			t.Fatalf("incorrect receipt %d %+v", i, seg)
		}
		name := fmt.Sprintf("%d.ts", seg.Sequence)
		must(t, os.WriteFile(filepath.Join(f.work, name), f.expect("GET", root+name, viewer, nil, nil, 200), 0600))
	}
	list := filepath.Join(f.work, "actual.m3u8")
	must(t, os.WriteFile(list, play, 0600))
	probed, err := exec.CommandContext(ctx, f.ff.ProbePath, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", list).Output()
	must(t, err)
	if strings.TrimSpace(string(probed)) != "100.000000" {
		t.Fatalf("probe=%s", probed)
	}
	vtt := f.expect("GET", root+"zh.vtt", viewer, nil, nil, 200)
	for _, marker := range []string{"00:00:03.000", "00:01:03.000", "00:01:33.000"} {
		if !bytes.Contains(vtt, []byte(marker)) {
			t.Fatalf("missing actual subtitle %s", marker)
		}
	}
	f.expect("GET", root+"1.ts", blocked, nil, nil, 403)
	slotIndex := f.expect("GET", root+"slot/1/index.m3u8", viewer, nil, nil, 200)
	if bytes.Count(slotIndex, []byte("#EXTINF")) != 15 {
		t.Fatal("catchup included other slots")
	}
	guide := func(zone, token string) []catalog.GuideEntry {
		return fixtureJSON[[]catalog.GuideEntry](f, "GET", linearAPI+"/guide?zone="+zone, token, nil, "", 200)
	}
	cn, us := guide("Asia/Shanghai", viewer), guide("America/New_York", viewer)
	if len(cn) == 0 || len(cn) != len(us) || cn[0].Schedule != us[0].Schedule || cn[0].Local == us[0].Local || len(guide("UTC", blocked)) != 0 {
		t.Fatal("guide rights or local clocks mismatch")
	}
	t.Logf("MED5-03/05/07 authenticated HLS FFprobe=%s, 50 source segments verified in order, WebVTT 3/63/93s; same schedule %s, local times %s and %s", strings.TrimSpace(string(probed)), physical.ID, cn[0].Local, us[0].Local)
	other := approve(calendar("interrupt", at.Add(5*time.Minute), 60, first))
	for n := 0; n < 20; n += 2 {
		tick("primary", other.Starts.Add(time.Duration(n)*time.Second))
	}
	preview := fixtureJSON[catalog.Interruption](f, "POST", cpath(other)+"/interrupt", director, map[string]string{"programme_id": ad.ID, "return_policy": "resume"}, "", 200)
	if preview.Offset != 20000 || preview.Return.Sub(preview.Cut) != 10*time.Second {
		t.Fatalf("bad preview %+v", preview)
	}
	fixtureJSON[catalog.Interruption](f, "POST", cpath(other)+"/interrupt", director, map[string]string{"preview_id": preview.ID}, "", 200)
	for n := 20; n <= 70; n += 2 {
		tick("primary", other.Starts.Add(time.Duration(n)*time.Second))
	}
	segments := report(other).Segments
	if len(segments) != 35 || segments[10].Kind != "interrupt" || segments[14].Kind != "interrupt" || segments[15].Programme != first.ID || segments[15].Source != 20000 {
		t.Fatal("incorrect interruption return")
	}
	t.Log("MED5-04 announcement occupied seconds 20–30; next news segment resumed at 20000ms")
	missed := approve(calendar("missed", at.Add(9*time.Minute), 10, ad))
	tick("primary", missed.Ends)
	tick("backup", missed.Ends)
	m := report(missed)
	if len(m.Segments) != 0 || len(m.Makeups) != 1 {
		t.Fatal("missed slot incorrectly reported")
	}
	makeup := func() string {
		return fixtureJSON[map[string]string](f, "POST", cpath(missed)+"/makeup", editor, map[string]any{"slot": 0, "starts": at.Add(11 * time.Minute)}, "", 201)["schedule"]
	}
	newID := makeup()
	if newID != makeup() {
		t.Fatal("duplicate makeup")
	}
	newCal := approve(report(catalog.LinearCalendar{ID: newID}).Calendar)
	for n := 0; n <= 10; n += 2 {
		tick("backup", newCal.Starts.Add(time.Duration(n)*time.Second))
	}
	if report(missed).Makeups[0].Future != newID || len(report(newCal).Segments) != 5 {
		t.Fatal("missing makeup lineage")
	}
	t.Log("MED5-06 repeated makeup returned same future schedule; five confirmed media receipts")
	faultTime := at.Add(15 * time.Minute)
	shortRights := register(adRel, "short-rights", faultTime.Add(5*time.Second))
	fault := calendar("failover", faultTime, 10, shortRights)
	fault.Filler = ad.ID
	fault = approve(edit(fault))
	fixtureJSON[any](f, "POST", "/api/linear/"+fault.ID+"/reservations/0", viewer, nil, "", 200)
	tick("primary", faultTime)
	tick("backup", faultTime.Add(2*time.Second))
	tick("backup", faultTime.Add(2800*time.Millisecond))
	for n := 4; n <= 10; n += 2 {
		tick("backup", faultTime.Add(time.Duration(n)*time.Second))
	}
	s := report(fault)
	if len(s.Segments) != 5 || s.Segments[0].Node != "primary" || s.Segments[1].Node != "backup" || s.Segments[1].Source != 2000 || s.Segments[2].Kind != "filler" || len(s.Makeups) != 1 {
		t.Fatalf("incorrect failover %+v", s)
	}
	id, err := f.db.Identify(ctx, viewer)
	must(t, err)
	_, _, err = f.db.LinearMedia(ctx, id, fault.ID, 1, faultTime.Add(11*time.Second))
	if err != catalog.ErrDenied {
		t.Fatalf("expired reservation granted access: %v", err)
	}
	t.Log("MED5-08 backup resumed source 2000ms; 3 subsequent segments used approved filler; reservation lost expired rights")
	if runner := os.Getenv("MEDIA_LINEAR_BROWSER"); runner != "" {
		cmd := exec.CommandContext(ctx, "node", runner)
		input, _ := json.Marshal(map[string]string{"origin": f.server.URL, "editor": editor, "viewer": viewer, "physical": physical.ID, "programme": ad.ID, "starts": at.Add(24 * time.Minute).Format(time.RFC3339Nano)})
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("browser: %v %s", err, out)
		}
		t.Log(string(out))
	}
	if !slices.Contains(first.Languages, "zh") {
		t.Fatal("pinned metadata")
	}
}
