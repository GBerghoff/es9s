package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestSnapshotsResultJSONNeverNull(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, NewSnapshotsResult(nil, nil)); err != nil {
		t.Fatalf("WriteJSON failed: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "null") || !strings.Contains(got, `"repositories": []`) || !strings.Contains(got, `"snapshots": []`) {
		t.Fatalf("expected empty JSON arrays without null, got:\n%s", got)
	}
}

func TestSnapshotsTextAndHighlighting(t *testing.T) {
	repos := []client.SnapshotRepo{
		{Name: "s3-prod", Type: "s3", Location: "corp-backups/prod\x1b]52;c;evil\x07"},
	}
	snaps := []client.SnapshotInfo{
		{
			Repository:       "s3-prod",
			ID:               "daily-2026-12-18",
			Status:           "IN_PROGRESS",
			StartEpoch:       1700000900,
			StartTime:        "03:00:00",
			Duration:         "45s",
			Indices:          14,
			SuccessfulShards: 10,
			FailedShards:     0,
			TotalShards:      28,
		},
		{
			Repository:       "s3-prod",
			ID:               "daily-2026-12-17",
			Status:           "PARTIAL",
			StartEpoch:       1700000500,
			Duration:         "2.4m",
			Indices:          14,
			SuccessfulShards: 26,
			FailedShards:     2,
			TotalShards:      28,
		},
		{
			Repository:       "s3-prod",
			ID:               "daily-2026-12-16",
			Status:           "FAILED",
			StartEpoch:       1700000100,
			StartTime:        "01:00:00",
			Duration:         "12s",
			Indices:          14,
			SuccessfulShards: 0,
			FailedShards:     28,
			TotalShards:      28,
		},
	}

	plain := SnapshotsText(repos, snaps, ui.NewStyles(false))
	for _, want := range []string{
		"REPOSITORIES",
		"s3-prod",
		"corp-backups/prod",
		"SNAPSHOTS",
		"REPO",
		"SNAPSHOT",
		"STATUS",
		"START",
		"DURATION",
		"INDICES",
		"SHARDS (ok/fail)",
		"IN_PROGRESS",
		"PARTIAL",
		"FAILED",
		"26/2",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("SnapshotsText missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "\x1b") {
		t.Fatalf("expected OSC escape sanitized from plain output:\n%s", plain)
	}
	if !strings.Contains(plain, "2023-11-14 ") || strings.Contains(plain, "03:00:00") || strings.Contains(plain, "01:00:00") {
		t.Fatalf("expected StartEpoch formatted consistently as full UTC timestamp without time-only StartTime:\n%s", plain)
	}

	colored := SnapshotsText(repos, snaps, ui.NewStyles(true))
	if !strings.Contains(colored, "\x1b[") {
		t.Fatalf("expected ANSI highlighting in color mode:\n%s", colored)
	}

	empty := SnapshotsText(nil, nil, ui.NewStyles(false))
	if !strings.Contains(empty, "No snapshot repositories configured.") || !strings.Contains(empty, "No snapshots matched.") {
		t.Fatalf("unexpected empty SnapshotsText:\n%s", empty)
	}
}

func TestSnapshotsShortCompactBoundsAndPriority(t *testing.T) {
	repos := []client.SnapshotRepo{
		{Name: "s3-prod", Type: "s3", Location: "bkt/prod"},
		{Name: "fs-local", Type: "fs", Location: "/mnt/snaps"},
	}
	var snaps []client.SnapshotInfo
	for i := 1; i <= 12; i++ {
		snaps = append(snaps, client.SnapshotInfo{
			Repository:       "s3-prod",
			ID:               "ok-snap",
			Status:           "SUCCESS",
			StartEpoch:       int64(1700000000 + i*100),
			StartTime:        "01:00:00",
			Duration:         "1m",
			Indices:          5,
			SuccessfulShards: 10,
		})
	}
	snaps = append(snaps,
		client.SnapshotInfo{
			Repository:       "s3-prod",
			ID:               "broken-snap",
			Status:           "FAILED",
			StartEpoch:       1699990000,
			StartTime:        "00:10:00",
			Duration:         "9s",
			Indices:          5,
			SuccessfulShards: 2,
			FailedShards:     8,
		},
		client.SnapshotInfo{
			Repository:       "fs-local",
			ID:               "running-snap",
			Status:           "IN_PROGRESS",
			StartEpoch:       1700099999,
			StartTime:        "04:00:00",
			Duration:         "30s",
			Indices:          3,
			SuccessfulShards: 1,
		},
	)

	shortOut := SnapshotsShort(repos, snaps, ui.NewStyles(false))
	lines := strings.Split(strings.TrimRight(shortOut, "\n"), "\n")
	if len(lines) < 3 || len(lines) > 10 {
		t.Fatalf("expected 3-10 lines in SnapshotsShort, got %d:\n%s", len(lines), shortOut)
	}
	if !strings.Contains(lines[0], "repos: 2  snapshots: 14 (ok=12 in_progress=1 failed=1)") {
		t.Fatalf("unexpected header line: %q", lines[0])
	}
	if !strings.Contains(shortOut, "broken-snap") || !strings.Contains(shortOut, "running-snap") || !strings.Contains(shortOut, "+9 more snapshot(s)") {
		t.Fatalf("expected failed and in_progress snapshots surfaced in SnapshotsShort:\n%s", shortOut)
	}

	emptyShort := SnapshotsShort(nil, nil, ui.NewStyles(false))
	emptyLines := strings.Split(strings.TrimRight(emptyShort, "\n"), "\n")
	if len(emptyLines) != 3 {
		t.Fatalf("expected 3 lines for empty SnapshotsShort, got %d:\n%s", len(emptyLines), emptyShort)
	}
}
