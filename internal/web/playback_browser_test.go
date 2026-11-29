package web

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/axin2024/media-stream/internal/catalog"
)

func verifyStudioBrowser(t *testing.T, client testClient, script string, settings ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	server := httptest.NewServer(client.handler)
	defer server.Close()
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Env = append(append(os.Environ(), "MEDIA_STUDIO_TEST_ORIGIN="+server.URL), settings...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	must(t, cmd.Run())
}

func verifyRecordingDirectory(t *testing.T, client testClient, script, editor, viewer, capture string, finish func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	server := httptest.NewServer(client.handler)
	defer server.Close()
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Env = append(os.Environ(), "MEDIA_STUDIO_TEST_ORIGIN="+server.URL, "MEDIA_DIRECTORY_EDITOR="+editor,
		"MEDIA_DIRECTORY_VIEWER="+viewer, "MEDIA_DIRECTORY_CAPTURE="+capture)
	cmd.Stderr = os.Stderr
	output, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	lines := bufio.NewScanner(output)
	if !lines.Scan() || lines.Text() != "recording" {
		t.Fatal("The browser did not verify the recording and archive states.")
	}
	finish()
	for lines.Scan() {
		t.Log(lines.Text())
	}
	must(t, lines.Err())
	must(t, cmd.Wait())
}

func verifyPlaybackStates(t *testing.T, client testClient, db *catalog.Store, dsn, owner, recording, script string) {
	t.Helper()
	qa := os.Getenv("V3_QA_DIR") != "" && os.Getenv("MEDIA_PLAYBACK_EVIDENCE") != ""
	timeout := 45 * time.Second
	if qa {
		timeout = 150 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	client.request("POST", "/api/channels", owner, jsonInput(t, catalog.Channel{
		Key: "quiet", Title: "Reserved studio", From: time.Now().Add(-time.Minute), Until: time.Now().Add(time.Hour),
	}), nil, 201)
	viewer, err := db.Provision(ctx, "studio", "playback-expiry", "viewer", "", time.Now().Add(time.Hour))
	must(t, err)
	server := httptest.NewServer(client.handler)
	defer server.Close()
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Env = append(os.Environ(), "MEDIA_PLAYBACK_ORIGIN="+server.URL, "MEDIA_PLAYBACK_RECORDING="+recording, "MEDIA_PLAYBACK_VIEWER="+viewer.Secret)
	if qa {
		workbenchViewer, err := db.Provision(ctx, "studio", "playback-workbench", "viewer", "", time.Now().Add(time.Hour))
		must(t, err)
		cmd.Env = append(cmd.Env, "MEDIA_PLAYBACK_WORKBENCH_VIEWER="+workbenchViewer.Secret)
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	proof := bufio.NewScanner(out)
	if !proof.Scan() || proof.Text() != "viewing" {
		t.Fatal("Browser did not read the empty and playable states")
	}
	conn, err := sql.Open("mysql", dsn)
	must(t, err)
	defer conn.Close()
	digest := sha256.Sum256([]byte(viewer.Secret))
	result, err := conn.ExecContext(ctx, "UPDATE credentials SET expires_at=UTC_TIMESTAMP(6) WHERE digest=? AND label='playback-expiry'", digest[:])
	must(t, err)
	changed, err := result.RowsAffected()
	must(t, err)
	if changed != 1 {
		t.Fatalf("Expired %d test grants, expected 1", changed)
	}
	client.request("GET", "/api/recordings/"+recording, viewer.Secret, nil, nil, 403)
	if !proof.Scan() {
		t.Fatal("Browser did not read the expired authorization state")
	}
	t.Log(proof.Text())
	must(t, cmd.Wait())
}
