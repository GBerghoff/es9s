package ui

import (
	"strings"
	"testing"
)

func TestHealthBadgeSanitization(t *testing.T) {
	st := NewStyles(false)
	got := st.HealthBadge("degraded\x1b]52;c;evil\x07")
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\x07") {
		t.Fatalf("HealthBadge leaked terminal escape: %q", got)
	}
	if got != "DEGRADED" {
		t.Fatalf("HealthBadge() = %q, want DEGRADED", got)
	}
}
