//go:build live

package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestLiveClusterTUI(t *testing.T) {
	liveURL := strings.TrimSpace(os.Getenv("ES9S_LIVE_URL"))
	if liveURL == "" {
		t.Fatal("ES9S_LIVE_URL must be set when running -tags=live")
	}
	wantFlavor := strings.TrimSpace(os.Getenv("ES9S_LIVE_FLAVOR"))

	c, err := client.New(config.Resolved{URL: liveURL, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	m := NewModel(c, ui.NewStyles(false), Options{DisableOSClipboard: true})
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	if m.errMsg != "" {
		t.Fatalf("live fetchClusterCmd error: %s", m.errMsg)
	}
	if wantFlavor != "" && string(m.info.Flavor) != wantFlavor {
		t.Fatalf("live flavor = %q, want %q", m.info.Flavor, wantFlavor)
	}

	assertFixedGridBounds(t, m)
	view := m.View().Content
	if !strings.Contains(view, "YELLOW") || !strings.Contains(view, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected live Triage TUI view:\n%s", view)
	}

	// Switch through all 7 views and verify fixed grid bounds & live data.
	for _, key := range []rune{'2', '3', '4', '5', '6', '7'} {
		next, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		m = runModelCmd(t, next.(Model), cmd)
		assertFixedGridBounds(t, m)
	}

	// Verify 2 Nodes thread-pool Split Inspector drill-down.
	next, _ := m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	m = next.(Model)
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = runModelCmd(t, next.(Model), cmd)
	if !m.inspectorOpen || !strings.Contains(m.View().Content, "LIVE REJ/S") {
		t.Fatalf("expected live node thread-pools Split Inspector, got:\n%s", m.View().Content)
	}
	m.closeInspector()

	// Verify 3 Indices shows .ds-logs-app data stream and inline payments-write★ alias by default.
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	idxContent := m.View().Content
	if !strings.Contains(idxContent, ".ds-logs-app") || !strings.Contains(idxContent, "payments-write") {
		t.Fatalf("expected .ds-logs-app and payments-write on 3 Indices view:\n%s", idxContent)
	}

	// Verify 4 Aliases view contains payments-write.
	next, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m = next.(Model)
	if !strings.Contains(m.View().Content, "payments-write") {
		t.Fatalf("expected payments-write on 4 Aliases view:\n%s", m.View().Content)
	}

	// Verify 5 Shards Split Inspector Allocation Explain on live unassigned shard.
	next, _ = m.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = runModelCmd(t, next.(Model), cmd)
	if !m.inspectorOpen || !strings.Contains(m.View().Content, "SINGLE_NODE_REPLICA") {
		t.Fatalf("expected live shard explain Split Inspector, got:\n%s", m.View().Content)
	}
}
