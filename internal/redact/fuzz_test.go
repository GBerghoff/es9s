package redact

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzRedactAndSanitize(f *testing.F) {
	f.Add("cluster\x1b[31m-evil\x1b[0m\x1b]0;title\x07\r\n", "p@ssword", "tok123")
	f.Add("\u009b31m\u009d52;c;YQ==\u009c\x1bP123\x1b\\\u202e\u2066\xff", "sec:ret@1", "api_tok")
	f.Add("line1\tcol\nline2\r", "my pass", "jwt.val")

	f.Fuzz(func(t *testing.T, raw, pass, token string) {
		term := SanitizeTerminal(raw)
		if !utf8.ValidString(term) {
			t.Fatalf("SanitizeTerminal produced invalid UTF-8: %q", term)
		}
		if SanitizeTerminal(term) != term {
			t.Fatalf("SanitizeTerminal not idempotent: %q", term)
		}
		for _, r := range term {
			if r == '\n' || r == '\t' {
				continue
			}
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBiDiControl(r) {
				t.Fatalf("SanitizeTerminal leaked forbidden rune %U in %q", r, term)
			}
		}

		inl := SanitizeInline(raw)
		if !utf8.ValidString(inl) {
			t.Fatalf("SanitizeInline produced invalid UTF-8: %q", inl)
		}
		if SanitizeInline(inl) != inl {
			t.Fatalf("SanitizeInline not idempotent: %q", inl)
		}
		for _, r := range inl {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBiDiControl(r) {
				t.Fatalf("SanitizeInline leaked forbidden rune %U in %q", r, inl)
			}
		}

		safePass := "pw_" + strings.Map(func(r rune) rune {
			if r == '/' || r == '?' || r == '#' || r == '\r' || r == '\n' {
				return -1
			}
			return r
		}, pass)
		safeTok := "tk_" + strings.Map(func(r rune) rune {
			if r == '&' || r == '#' || r == '\r' || r == '\n' || r == ' ' || r == '"' || r == '\'' || r == '<' || r == '>' {
				return -1
			}
			return r
		}, token)

		crafted := "https://elastic:" + safePass + "@cluster.example.com:9200/_cat?token=" + safeTok
		if gotURL := URL(crafted); strings.Contains(gotURL, safePass) || strings.Contains(gotURL, safeTok) {
			t.Fatalf("URL leaked secret in %q -> %q", crafted, gotURL)
		}

		errText := `Get "` + crafted + `": Authorization: Bearer ` + safeTok + ` failed ` + safePass
		scrubbed := ScrubSecrets(errText, safePass, safeTok)
		if strings.Contains(scrubbed, safePass) || strings.Contains(scrubbed, safeTok) {
			t.Fatalf("ScrubSecrets leaked secret in %q -> %q", errText, scrubbed)
		}
	})
}
