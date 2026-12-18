package render

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/ui"
)

const shortSnapshotLimit = 5

// SnapshotsResult bundles registered snapshot repositories and matching snapshots for JSON output.
type SnapshotsResult struct {
	Repositories []client.SnapshotRepo `json:"repositories"`
	Snapshots    []client.SnapshotInfo `json:"snapshots"`
}

// NewSnapshotsResult constructs a SnapshotsResult guaranteeing non-nil slices for JSON serialization.
func NewSnapshotsResult(repos []client.SnapshotRepo, snaps []client.SnapshotInfo) SnapshotsResult {
	if repos == nil {
		repos = []client.SnapshotRepo{}
	}
	if snaps == nil {
		snaps = []client.SnapshotInfo{}
	}
	return SnapshotsResult{
		Repositories: repos,
		Snapshots:    snaps,
	}
}

// IsFailedSnapshotStatus reports whether status represents a failed, partial, or incompatible snapshot.
func IsFailedSnapshotStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "FAILED", "PARTIAL", "INCOMPATIBLE":
		return true
	default:
		return false
	}
}

// SnapshotsText renders snapshot repositories and snapshots as human-readable tables.
func SnapshotsText(repos []client.SnapshotRepo, snaps []client.SnapshotInfo, st ui.Styles) string {
	var b strings.Builder

	b.WriteString(st.Section.Render("REPOSITORIES") + "\n")
	if len(repos) == 0 {
		b.WriteString(st.Dim.Render("No snapshot repositories configured.") + "\n")
	} else {
		repoW := calcColWidth(14, 36, len(repos), func(i int) string { return sanitizeLine(repos[i].Name) })
		typeW := calcColWidth(8, 18, len(repos), func(i int) string { return sanitizeLine(repos[i].Type) })
		locW := calcColWidth(16, 64, len(repos), func(i int) string { return nonEmptyDash(sanitizeLine(repos[i].Location)) })

		fmt.Fprintf(&b, "%s %s %s\n",
			PadRight("REPO", repoW),
			PadRight("TYPE", typeW),
			"LOCATION",
		)
		b.WriteString(st.Divider.Render(strings.Repeat("-", repoW+typeW+locW+2)) + "\n")

		for _, r := range repos {
			fmt.Fprintf(&b, "%s %s %s\n",
				PadRight(sanitizeLine(r.Name), repoW),
				PadRight(nonEmptyDash(sanitizeLine(r.Type)), typeW),
				nonEmptyDash(sanitizeLine(r.Location)),
			)
		}
	}

	b.WriteString("\n" + st.Section.Render("SNAPSHOTS") + "\n")
	if len(snaps) == 0 {
		b.WriteString(st.Dim.Render("No snapshots matched.") + "\n")
		return b.String()
	}

	repoColW := calcColWidth(12, 32, len(snaps), func(i int) string { return sanitizeLine(snaps[i].Repository) })
	snapColW := calcColWidth(20, 48, len(snaps), func(i int) string { return sanitizeLine(snaps[i].ID) })
	statusColW := calcColWidth(12, 16, len(snaps), func(i int) string { return sanitizeLine(snaps[i].Status) })
	startColW := calcColWidth(10, 22, len(snaps), func(i int) string { return formatSnapshotStart(snaps[i]) })
	durColW := calcColWidth(8, 14, len(snaps), func(i int) string { return nonEmptyDash(sanitizeLine(snaps[i].Duration)) })
	const shardsHdr = "SHARDS (ok/fail)"
	shardsColW := calcColWidth(len(shardsHdr), 20, len(snaps), func(i int) string {
		return fmt.Sprintf("%d/%d", snaps[i].SuccessfulShards, snaps[i].FailedShards)
	})

	fmt.Fprintf(&b, "%s %s %s %s %s %7s %s\n",
		PadRight("REPO", repoColW),
		PadRight("SNAPSHOT", snapColW),
		PadRight("STATUS", statusColW),
		PadRight("START", startColW),
		PadLeft("DURATION", durColW),
		"INDICES",
		PadLeft(shardsHdr, shardsColW),
	)
	totalW := repoColW + snapColW + statusColW + startColW + durColW + 7 + shardsColW + 6
	b.WriteString(st.Divider.Render(strings.Repeat("-", totalW)) + "\n")

	for _, s := range snaps {
		statusRaw := strings.ToUpper(strings.TrimSpace(sanitizeLine(s.Status)))
		if statusRaw == "" {
			statusRaw = "UNKNOWN"
		}
		statusCell := styleSnapshotStatus(PadRight(statusRaw, statusColW), statusRaw, st)

		shardsRaw := fmt.Sprintf("%d/%d", s.SuccessfulShards, s.FailedShards)
		shardsCell := PadLeft(shardsRaw, shardsColW)
		if s.FailedShards > 0 {
			shardsCell = st.Fail.Render(shardsCell)
		}

		fmt.Fprintf(&b, "%s %s %s %s %s %7d %s\n",
			PadRight(nonEmptyDash(sanitizeLine(s.Repository)), repoColW),
			PadRight(nonEmptyDash(sanitizeLine(s.ID)), snapColW),
			statusCell,
			PadRight(formatSnapshotStart(s), startColW),
			PadLeft(nonEmptyDash(sanitizeLine(s.Duration)), durColW),
			s.Indices,
			shardsCell,
		)
	}
	return b.String()
}

// SnapshotsShort formats a compact 3-10 line summary of snapshot repositories and recent/failed snapshots.
func SnapshotsShort(repos []client.SnapshotRepo, snaps []client.SnapshotInfo, st ui.Styles) string {
	var okCount, inProgCount, failedCount int
	for _, s := range snaps {
		upper := strings.ToUpper(strings.TrimSpace(s.Status))
		switch {
		case upper == "SUCCESS":
			okCount++
		case upper == "IN_PROGRESS":
			inProgCount++
		case IsFailedSnapshotStatus(upper):
			failedCount++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "repos: %d  snapshots: %d (ok=%d in_progress=%d failed=%d)\n",
		len(repos), len(snaps), okCount, inProgCount, failedCount)

	if len(repos) == 0 {
		fmt.Fprintf(&b, "repositories: %s\n", st.Dim.Render("none"))
	} else {
		repoLimit := min(len(repos), shortItemLimit)
		parts := make([]string, 0, repoLimit+1)
		for i := 0; i < repoLimit; i++ {
			r := repos[i]
			typ := sanitizeLine(r.Type)
			if typ != "" {
				parts = append(parts, fmt.Sprintf("%s(%s)", sanitizeLine(r.Name), typ))
			} else {
				parts = append(parts, sanitizeLine(r.Name))
			}
		}
		if len(repos) > repoLimit {
			parts = append(parts, fmt.Sprintf("+%d more", len(repos)-repoLimit))
		}
		fmt.Fprintf(&b, "repositories: %s\n", strings.Join(parts, ", "))
	}

	if len(snaps) == 0 {
		fmt.Fprintf(&b, "recent: %s\n", st.Dim.Render("none"))
		return b.String()
	}

	ordered := prioritizeSnapshotsForShort(snaps)
	limit := min(len(ordered), shortSnapshotLimit)
	for i := 0; i < limit; i++ {
		s := ordered[i]
		statusRaw := strings.ToUpper(strings.TrimSpace(sanitizeLine(s.Status)))
		if statusRaw == "" {
			statusRaw = "UNKNOWN"
		}
		statusStyled := styleSnapshotStatus(PadRight(statusRaw, 11), statusRaw, st)
		fmt.Fprintf(&b, "  %s %s/%s start=%s dur=%s idx=%d shards=%d/%d\n",
			statusStyled,
			Truncate(nonEmptyDash(sanitizeLine(s.Repository)), 20),
			Truncate(nonEmptyDash(sanitizeLine(s.ID)), 32),
			formatSnapshotStart(s),
			nonEmptyDash(sanitizeLine(s.Duration)),
			s.Indices,
			s.SuccessfulShards,
			s.FailedShards,
		)
	}
	if len(ordered) > limit {
		fmt.Fprintf(&b, "more:   +%d more snapshot(s)\n", len(ordered)-limit)
	}
	return b.String()
}

func prioritizeSnapshotsForShort(snaps []client.SnapshotInfo) []client.SnapshotInfo {
	rank := func(status string) int {
		upper := strings.ToUpper(strings.TrimSpace(status))
		switch {
		case IsFailedSnapshotStatus(upper):
			return 0
		case upper == "IN_PROGRESS":
			return 1
		default:
			return 2
		}
	}
	cp := make([]client.SnapshotInfo, len(snaps))
	copy(cp, snaps)
	sort.SliceStable(cp, func(i, j int) bool {
		ri, rj := rank(cp[i].Status), rank(cp[j].Status)
		if ri != rj {
			return ri < rj
		}
		return cp[i].StartEpoch > cp[j].StartEpoch
	})
	return cp
}

func styleSnapshotStatus(cell, statusUpper string, st ui.Styles) string {
	switch statusUpper {
	case "SUCCESS":
		return st.Pass.Render(cell)
	case "IN_PROGRESS", "PARTIAL":
		return st.Warn.Render(cell)
	case "FAILED", "INCOMPATIBLE":
		return st.Fail.Render(cell)
	default:
		return cell
	}
}

func formatSnapshotStart(s client.SnapshotInfo) string {
	if t := strings.TrimSpace(sanitizeLine(s.StartTime)); t != "" {
		return t
	}
	if s.StartEpoch > 0 {
		sec := s.StartEpoch
		if sec > 100_000_000_000 {
			sec /= 1000
		}
		return time.Unix(sec, 0).UTC().Format("2006-01-02 15:04:05")
	}
	return "-"
}

func nonEmptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
