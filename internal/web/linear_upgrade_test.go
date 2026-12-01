package web

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
	"github.com/axin2024/media-stream/internal/media"
	"github.com/axin2024/media-stream/internal/pipeline"
)

// This fixture also compiles against the V4 release. Both restored copies use
// the original credential and the original pending job, including its media.
func TestMySQLLinearUpgrade(t *testing.T) {
	mode := os.Getenv("MEDIA_LINEAR_UPGRADE")
	if mode == "" {
		t.Skip("set MEDIA_LINEAR_UPGRADE, MEDIA_LINEAR_BACKUP and the production fixture variables")
	}
	type fixture struct {
		Owner, Source, Job, Recording, PartDigest string
		PartKey                                   string
	}
	ctx := t.Context()
	dir := os.Getenv("MEDIA_LINEAR_BACKUP")
	if mode == "seed" {
		f := newProductionFixtureFor(t, 5000, "archive-linear")
		fixtureJSON[catalog.Rundown](f, "PUT", f.base+"/rundown", f.owner, catalog.RundownChange{Expected: f.production.RundownRev,
			Items: []catalog.RundownItem{{ID: "ID", Title: "Archive", Slot: "CONT", Kind: "slate", Out: 125}}}, "", 200)
		ctrl := f.control(f.owner, 0, 60)
		fixtureJSON[catalog.Production](f, "POST", f.base+"/start", f.owner, map[string]uint64{"expected_control_epoch": ctrl.ControlEpoch}, "", 202)
		p := f.waitProduction(func(p catalog.Production) bool { return p.State == "sealed" }, time.Minute)
		src := fixtureJSON[catalog.PostSource](f, "POST", f.base+"/post/sources", f.owner, map[string]string{"track": "720p", "audio_track": "programme-mix"}, "", 201)
		parts, err := f.db.PostParts(ctx, src.ID, 0, 5000)
		must(t, err)
		if src.Duration != 5000 || len(parts) != 1 {
			t.Fatal("missing archived media")
		}
		job := fixtureJSON[catalog.PostJob](f, "POST", "/api/post/sources/"+src.ID+"/jobs", f.owner, catalog.PostJobSpec{Kind: "clip", From: 0, To: 4000}, "", 202)
		if job.State != "queued" {
			t.Fatal(job.State)
		}
		part := parts[0].Blob
		data, err := json.Marshal(fixture{f.owner, src.ID, job.ID, p.Output, fmt.Sprintf("%x", part.Digest), part.Key})
		must(t, err)
		must(t, os.WriteFile(filepath.Join(dir, "resume.json"), data, 0600))
		must(t, os.CopyFS(filepath.Join(dir, "blobs"), os.DirFS(filepath.Join(f.work, "blobs"))))
		t.Logf("V4 sealed %s, 5s physical recording, queued job %s", p.Output, job.ID)
		return
	}
	var v fixture
	body, err := os.ReadFile(filepath.Join(dir, "resume.json"))
	must(t, err)
	must(t, json.Unmarshal(body, &v))
	dsn := os.Getenv("MEDIA_STREAM_TEST_PRODUCTION_DSN")
	db, err := catalog.Open(ctx, dsn, []byte("production-fixture-only-signing-key-32-bytes"))
	must(t, err)
	defer db.Close()
	access, err := db.Identify(ctx, v.Owner)
	must(t, err)
	if access.Role != "owner" || access.Tenant != "archive-linear" {
		t.Fatal("legacy credential changed")
	}
	dataDir := filepath.Join(t.TempDir(), "restored")
	must(t, os.CopyFS(dataDir, os.DirFS(filepath.Join(dir, "blobs"))))
	files, err := media.OpenFiles(dataDir)
	must(t, err)
	defer files.Close()
	parts, err := db.PostParts(ctx, v.Source, 0, 5000)
	must(t, err)
	if len(parts) != 1 || parts[0].Blob.Key != v.PartKey {
		t.Fatal("legacy recording part changed")
	}
	file, err := files.Open(parts[0].Blob)
	must(t, err)
	sum := sha256.New()
	_, err = io.Copy(sum, file)
	must(t, err)
	must(t, file.Close())
	if fmt.Sprintf("%x", sum.Sum(nil)) != v.PartDigest {
		t.Fatal("restored TS digest mismatch")
	}
	before, err := db.PostJob(ctx, access, v.Source, v.Job)
	must(t, err)
	if before.State != "queued" {
		t.Fatal(before.State)
	}
	const node = "archive-worker"
	must(t, db.RegisterNode(ctx, node, 1, true))
	ff := os.Getenv("MEDIA_STREAM_TEST_FFMPEG")
	w := pipeline.Worker{Catalog: db, Files: files, Node: node, FFmpeg: media.FFmpeg{Path: ff, ProbePath: filepath.Join(filepath.Dir(ff), "ffprobe"+filepath.Ext(ff)), Threads: 2}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	must(t, w.Step(ctx))
	must(t, w.Step(ctx))
	job, err := db.PostJob(ctx, access, v.Source, v.Job)
	must(t, err)
	if job.State != "ready" || job.Attempt != 1 || len(job.Artifacts) != 1 {
		t.Fatalf("recovery state=%s attempts=%d assets=%d", job.State, job.Attempt, len(job.Artifacts))
	}
	t.Logf("old credential read original %s; original TS %s; job %s -> ready once, output %s", v.Recording, v.PartDigest, v.Job, job.Artifacts[0].Digest)
}
