package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/ui"
)

func FuzzFlattenMappings(f *testing.F) {
	seeds := []string{
		`{}`,
		`{"logs":{"mappings":{"properties":{"timestamp":{"type":"date"},"message":{"type":"text","fields":{"keyword":{"type":"keyword"}}}}}}}`,
		`{"logs-1":{"mappings":{"properties":{"status":{"type":"integer"},"http":{"properties":{"method":{"type":"keyword"}}}}}},"logs-2":{"mappings":{"properties":{"status":{"type":"keyword"},"http":{"properties":{"code":{"type":"integer"}}}}}}}`,
		`{"legacy":{"mappings":{"_doc":{"properties":{"host":{"type":"keyword"}}}}}}`,
		`{"broken":{"mappings":"not-an-object"}}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			return
		}
		got := FlattenMappings(raw)
		for i, m := range got {
			if m.Type == "" {
				t.Fatalf("empty type on mapping %+v", m)
			}
			if i > 0 && got[i-1].Path >= m.Path {
				t.Fatalf("mappings not strictly sorted/deduplicated: %q >= %q", got[i-1].Path, m.Path)
			}
			for j := 1; j < len(m.Subfields); j++ {
				if m.Subfields[j-1] >= m.Subfields[j] {
					t.Fatalf("subfields not strictly sorted/deduplicated on %q: %v", m.Path, m.Subfields)
				}
			}
		}
	})
}

func FuzzFormatJSON(f *testing.F) {
	seeds := [][]byte{
		[]byte(``),
		[]byte(`   `),
		[]byte(`{"a":1,"b":"ok","c":true,"d":null,"e":[1,2,3]}`),
		[]byte(`{"msg":"\u001b[31mred\u001b[0m","num":-1.25e+10}`),
		[]byte("{\"bad\":\"\x1b[31mattack\x1b[0m\"}"),
		[]byte("not json \x1b]0;title\x07\x7f"),
		[]byte("{\"c1\":\"\xc2\x9b[31m\"}"),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	plainStyle := ui.NewStyles(false)
	colorStyle := ui.NewStyles(true)

	f.Fuzz(func(t *testing.T, data []byte) {
		plain := FormatJSON(data, plainStyle)
		if strings.Contains(plain, "\x1b") {
			t.Fatalf("ANSI escape leaked into FormatJSON: %q", plain)
		}
		for _, r := range plain {
			if r == '\n' || r == '\t' {
				continue
			}
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
				t.Fatalf("control rune %U leaked into FormatJSON: %q", r, plain)
			}
		}
		if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && json.Valid(trimmed) && plain == "" {
			t.Fatalf("valid non-empty JSON produced empty FormatJSON output")
		}
		_ = FormatJSON(data, colorStyle)
	})
}

func FuzzTruncate(f *testing.F) {
	type seed struct {
		s string
		w int
	}
	seeds := []seed{
		{"", 0},
		{"", 10},
		{"abcdefghij", -1},
		{"abcdefghij", 0},
		{"abcdefghij", 3},
		{"abcdefghij", 6},
		{"日本語テスト", 1},
		{"日本語テスト", 3},
		{"日本語テスト", 6},
		{"日本語テスト", 7},
		{"🚀🔥✨🎉", 5},
		{"👨‍👩‍👧‍👦abc", 5},
		{"e\u0301e\u0301e\u0301", 4},
		{"mixed日本語abc", 8},
		{"\xf0\x9f\x910\xe20\xf0000", 5},
	}
	for _, tc := range seeds {
		f.Add(tc.s, tc.w)
	}

	f.Fuzz(func(t *testing.T, s string, maxWidth int) {
		got := Truncate(s, maxWidth)
		if maxWidth <= 0 {
			if got != "" {
				t.Fatalf("Truncate(%q, %d) = %q, want empty", s, maxWidth, got)
			}
			return
		}
		if w := lipgloss.Width(got); w > maxWidth {
			t.Fatalf("Truncate(%q, %d) = %q has display width %d > %d", s, maxWidth, got, w, maxWidth)
		}
		if lipgloss.Width(s) <= maxWidth && got != s {
			t.Fatalf("Truncate(%q, %d) modified fitting string to %q", s, maxWidth, got)
		}
	})
}
