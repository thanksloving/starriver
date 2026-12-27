package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver/history"
)

func TestSample_OfflineReportAndHistory(t *testing.T) {
	dir := t.TempDir()
	cfg := options{config: "parallel.yml", dir: filepath.Join(dir, "runs"), id: "test", html: filepath.Join(dir, "run.html"), trace: true}
	var events bytes.Buffer
	ctx := context.Background()
	require.NoError(t, run(ctx, cfg, &events))
	assert.Contains(t, events.String(), `"kind":"pipeline.finished"`)
	assert.Contains(t, events.String(), `"iteration":4`)
	page, err := os.ReadFile(cfg.html)
	require.NoError(t, err)
	assert.Contains(t, string(page), "Daily digest")
	assert.ErrorIs(t, run(ctx, cfg, io.Discard), history.ErrExists)
	cfg.view = true
	cfg.config = "unavailable.yml"
	cfg.html = filepath.Join(dir, "from-history.html")
	var saved bytes.Buffer
	require.NoError(t, run(ctx, cfg, &saved))
	assert.Equal(t, events.String(), saved.String())
	reopened, err := os.ReadFile(cfg.html)
	require.NoError(t, err)
	assert.Equal(t, string(page), string(reopened))
	var list bytes.Buffer
	require.NoError(t, run(ctx, options{dir: cfg.dir, list: true}, &list))
	var summaries []history.Summary
	require.NoError(t, json.Unmarshal(list.Bytes(), &summaries))
	require.Len(t, summaries, 1)
	assert.Equal(t, "test", summaries[0].ID)
}

func TestSample_PreviewNeverExecutes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unknown.yml")
	require.NoError(t, os.WriteFile(path, []byte("pipeline: [{name: NotRegistered, task: offline}]"), 0600))
	cfg := options{config: path, plan: true, html: filepath.Join(dir, "plan.html")}
	require.NoError(t, run(context.Background(), cfg, io.Discard))
	page, err := os.ReadFile(cfg.html)
	require.NoError(t, err)
	assert.Contains(t, string(page), "NotRegistered")
	for _, bad := range []options{{id: "no-dir"}, {dir: dir}, {plan: true}, {view: true}, {resume: true}, {list: true}, {view: true, resume: true, id: "x", dir: dir}} {
		assert.Error(t, bad.validate())
	}
}

func TestSample_FailedRunStillProducesReport(t *testing.T) {
	dir := t.TempDir()
	cfg := options{config: filepath.Join(dir, "failed.yml"), html: filepath.Join(dir, "failed.html")}
	require.NoError(t, os.WriteFile(cfg.config, []byte("pipeline: [{name: TestNode, task: fail}]"), 0600))
	require.Error(t, run(context.Background(), cfg, io.Discard))
	page, err := os.ReadFile(cfg.html)
	require.NoError(t, err)
	assert.Contains(t, string(page), `"Status":"failure"`)
}
