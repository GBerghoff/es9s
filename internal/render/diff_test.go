package render

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/GBerghoff/es9s/internal/diff"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestDiffTextAndShortFormatting(t *testing.T) {
	st := ui.NewStyles(false)

	if DiffText(nil, st) != "" || DiffShort(nil, st) != "" {
		t.Fatal("expected empty output for nil report")
	}

	identicalRep := &diff.Report{
		Left:         diff.TargetSummary{Label: "staging:payments", Profile: "staging", Index: "payments", FieldCount: 12},
		Right:        diff.TargetSummary{Label: "prod:payments", Profile: "prod", Index: "payments", FieldCount: 12},
		Identical:    true,
		ExitCode:     exitcode.OK,
		MappingDiffs: []diff.FieldDiff{},
		SettingDiffs: []diff.SettingDiff{},
	}

	idText := DiffText(identicalRep, st)
	if !strings.Contains(idText, "staging:payments -> prod:payments") || !strings.Contains(idText, "IDENTICAL") || !strings.Contains(idText, "No schema or settings differences found.") {
		t.Fatalf("unexpected identical DiffText:\n%s", idText)
	}

	idShort := DiffShort(identicalRep, st)
	idLines := strings.Split(strings.TrimSuffix(idShort, "\n"), "\n")
	if len(idLines) != 3 || !strings.Contains(idShort, "diff: staging:payments -> prod:payments") || !strings.Contains(idShort, "status: IDENTICAL") {
		t.Fatalf("expected 3-line identical DiffShort, got %d lines:\n%s", len(idLines), idShort)
	}

	driftRep := &diff.Report{
		Left:      diff.TargetSummary{Label: "staging:payments", Profile: "staging", Index: "payments", FieldCount: 10},
		Right:     diff.TargetSummary{Label: "prod:payments", Profile: "prod", Index: "payments", FieldCount: 10},
		Identical: false,
		ExitCode:  exitcode.Warning,
		Summary: diff.DiffSummary{
			Breaking:       2,
			Warning:        1,
			Info:           1,
			MappingChanges: 4,
			SettingChanges: 2,
		},
		MappingDiffs: []diff.FieldDiff{
			{
				Path:      "status",
				Kind:      diff.MappingTypeMismatch,
				Severity:  diff.SeverityBreaking,
				LeftType:  "integer",
				RightType: "keyword",
			},
			{
				Path:           "error_msg",
				Kind:           diff.MappingMetaChanged,
				Severity:       diff.SeverityWarning,
				LeftType:       "text",
				RightType:      "text",
				LeftSubfields:  []string{"keyword:keyword"},
				RightSubfields: nil,
				Detail:         "subfields [keyword] -> []",
			},
			{
				Path:     "legacy_id",
				Kind:     diff.MappingRemoved,
				Severity: diff.SeverityWarning,
				LeftType: "long",
			},
			{
				Path:      "trace_id",
				Kind:      diff.MappingAdded,
				Severity:  diff.SeverityInfo,
				RightType: "keyword",
			},
		},
		SettingDiffs: []diff.SettingDiff{
			{
				Key:        "index.number_of_shards",
				Kind:       diff.SettingChanged,
				Severity:   diff.SeverityWarning,
				LeftValue:  "2",
				RightValue: "1",
			},
			{
				Key:        "index.refresh_interval",
				Kind:       diff.SettingChanged,
				Severity:   diff.SeverityWarning,
				LeftValue:  "1s",
				RightValue: "30s",
			},
		},
	}

	txt := DiffText(driftRep, st)
	for _, want := range []string{
		"staging:payments -> prod:payments",
		"2 breaking · 1 warning · 1 added",
		"MAPPING DRIFT",
		"! status: integer -> keyword [BREAKING]",
		"~ error_msg: subfields [keyword] -> [] [WARN]",
		"- legacy_id (long) [REMOVED]",
		"+ trace_id (keyword) [ADDED]",
		"SETTINGS DRIFT",
		"~ index.number_of_shards: 2 -> 1",
		"~ index.refresh_interval: 1s -> 30s",
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("DiffText missing %q:\n%s", want, txt)
		}
	}
}

func TestDiffShortLineBoundsAndSanitization(t *testing.T) {
	st := ui.NewStyles(false)

	mappings := make([]diff.FieldDiff, 0, 11)
	for i := 0; i < 10; i++ {
		mappings = append(mappings, diff.FieldDiff{
			Path:      fmt.Sprintf("field_%02d", i),
			Kind:      diff.MappingAdded,
			Severity:  diff.SeverityInfo,
			RightType: "keyword",
		})
	}
	// Put a breaking diff after 10 added diffs to ensure DiffShort prioritizes breaking into top 8.
	mappings = append(mappings, diff.FieldDiff{
		Path:      "evil_field\x1b]52;c;pwn\x07",
		Kind:      diff.MappingTypeMismatch,
		Severity:  diff.SeverityBreaking,
		LeftType:  "integer",
		RightType: "keyword\x1b[31m",
	})

	rep := &diff.Report{
		Left:         diff.TargetSummary{Label: "staging:payments\x1b[2J", Index: "payments"},
		Right:        diff.TargetSummary{Label: "prod:payments", Index: "payments"},
		Identical:    false,
		ExitCode:     exitcode.Warning,
		Summary:      diff.DiffSummary{Breaking: 1, Warning: 1, Info: 10, MappingChanges: 11, SettingChanges: 1},
		MappingDiffs: mappings,
		SettingDiffs: []diff.SettingDiff{
			{
				Key:        "index.refresh_interval",
				Kind:       diff.SettingChanged,
				Severity:   diff.SeverityWarning,
				LeftValue:  "1s",
				RightValue: "30s",
			},
		},
		Warnings: []string{"left settings conflict\x1b]0;title\x07"},
	}

	shortOut := DiffShort(rep, st)
	if strings.Contains(shortOut, "\x1b") || strings.Contains(shortOut, "\x07") {
		t.Fatalf("escape sequence leaked in DiffShort: %q", shortOut)
	}
	if !strings.Contains(shortOut, "diff: staging:payments -> prod:payments") {
		t.Fatalf("unexpected header in DiffShort:\n%s", shortOut)
	}
	if !strings.Contains(shortOut, "status: DRIFT (breaking=1 warn=1 info=10)") {
		t.Fatalf("unexpected status in DiffShort:\n%s", shortOut)
	}
	if !strings.Contains(shortOut, "! evil_field: integer -> keyword [BREAKING]") {
		t.Fatalf("expected breaking diff prioritized into top 8:\n%s", shortOut)
	}
	if !strings.Contains(shortOut, "+4 more diff(s)") {
		t.Fatalf("expected +4 more diff(s) overflow line:\n%s", shortOut)
	}

	lines := strings.Split(strings.TrimSuffix(shortOut, "\n"), "\n")
	if len(lines) < 3 || len(lines) > 12 {
		t.Fatalf("expected DiffShort between 3 and 12 lines, got %d:\n%s", len(lines), shortOut)
	}

	textOut := DiffText(rep, ui.NewStyles(false))
	if strings.Contains(textOut, "\x1b") || strings.Contains(textOut, "\x07") {
		t.Fatalf("escape sequence leaked in DiffText: %q", textOut)
	}
}

func TestFlattenMappingsParityWithDiffPackage(t *testing.T) {
	raw := map[string]any{
		"payments-v1": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"created_at": map[string]any{"type": "date", "format": "strict_date_optional_time"},
					"embedding":  map[string]any{"type": "dense_vector", "dims": json.Number("64")},
					"items": map[string]any{
						"type": "nested",
						"properties": map[string]any{
							"title": map[string]any{
								"type":       "text",
								"analyzer":   "english",
								"similarity": "BM25",
								"fields": map[string]any{
									"keyword": map[string]any{"type": "keyword", "ignore_above": json.Number("256")},
								},
							},
						},
					},
				},
			},
		},
	}

	rFlat := FlattenMappings(raw)
	dFlat := diff.FlattenMappings(raw)
	if len(rFlat) != len(dFlat) {
		t.Fatalf("field count mismatch: render=%d diff=%d", len(rFlat), len(dFlat))
	}
	for i := range rFlat {
		if rFlat[i].Path != dFlat[i].Path ||
			rFlat[i].Type != dFlat[i].Type ||
			rFlat[i].NestedParent != dFlat[i].NestedParent ||
			rFlat[i].Meta != dFlat[i].Meta ||
			strings.Join(rFlat[i].Subfields, ",") != strings.Join(dFlat[i].Subfields, ",") {
			t.Fatalf("mismatch at %d: render=%+v diff=%+v", i, rFlat[i], dFlat[i])
		}
	}
}

func TestDiffSettingsOnlyOmitsZeroFieldCount(t *testing.T) {
	st := ui.NewStyles(false)

	identicalSettingsOnly := &diff.Report{
		Left:              diff.TargetSummary{Label: "a", Index: "a", FieldCount: 0},
		Right:             diff.TargetSummary{Label: "b", Index: "b", FieldCount: 0},
		Identical:         true,
		ExitCode:          exitcode.OK,
		UnchangedSettings: []string{"index.number_of_shards"},
	}
	if txt := DiffText(identicalSettingsOnly, st); strings.Contains(txt, "Fields:") {
		t.Fatalf("expected settings-only DiffText to omit Fields: 0 -> 0:\n%s", txt)
	}
	if sh := DiffShort(identicalSettingsOnly, st); strings.Contains(sh, "fields=") {
		t.Fatalf("expected settings-only DiffShort to omit fields=0:\n%s", sh)
	}

	driftedSettingsOnly := &diff.Report{
		Left:      diff.TargetSummary{Label: "a", Index: "a", FieldCount: 0},
		Right:     diff.TargetSummary{Label: "b", Index: "b", FieldCount: 0},
		Identical: false,
		ExitCode:  exitcode.Warning,
		Summary:   diff.DiffSummary{Warning: 1, SettingChanges: 1},
		SettingDiffs: []diff.SettingDiff{
			{Key: "index.refresh_interval", Kind: diff.SettingChanged, Severity: diff.SeverityWarning, LeftValue: "1s", RightValue: "30s"},
		},
	}
	if txt := DiffText(driftedSettingsOnly, st); strings.Contains(txt, "Fields:") || !strings.Contains(txt, "Summary:") {
		t.Fatalf("expected drifted settings-only DiffText to omit Fields: 0 -> 0:\n%s", txt)
	}
	if strings.ContainsAny(DiffText(identicalSettingsOnly, st), "●▲✖✓") || strings.ContainsAny(DiffText(driftedSettingsOnly, st), "●▲✖✓") {
		t.Fatal("NO_COLOR DiffText emitted Unicode status glyph")
	}
}
