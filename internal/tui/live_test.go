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

	m := NewModel(c, ui.NewStyles(false))
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	if m.errMsg != "" {
		t.Fatalf("live fetchClusterCmd error: %s", m.errMsg)
	}
	if wantFlavor != "" && string(m.info.Flavor) != wantFlavor {
		t.Fatalf("live flavor = %q, want %q", m.info.Flavor, wantFlavor)
	}

	view := m.View().Content
	if !strings.Contains(view, "YELLOW") || !strings.Contains(view, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected live Doctor TUI view:\n%s", view)
	}

	// Switch through all 7 views and verify live data populates cleanly.
	for _, key := range []rune{'2', '3', '4', '5', '6', '7'} {
		next, _ := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		m = next.(Model)
		_ = m.View().Content
	}

	// Verify .ds-logs-app data stream index is visible by default on Indices view.
	next, _ := m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	m = next.(Model)
	if !strings.Contains(m.View().Content, ".ds-logs-app") {
		t.Fatalf("expected .ds-logs-app visible by default on Indices view:\n%s", m.View().Content)
	}

	// Verify Aliases view contains payments-write.
	next, _ = m.Update(tea.KeyPressMsg{Code: '7', Text: "7"})
	m = next.(Model)
	if !strings.Contains(m.View().Content, "payments-write") {
		t.Fatalf("expected payments-write on Aliases view:\n%s", m.View().Content)
	}

	// Verify Nodes view thread-pool drill-down.
	next, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m = next.(Model)
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayDetail || !strings.Contains(m.View().Content, "NODE") {
		t.Fatalf("expected live node thread-pools overlay, got:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)

	// Check Shards view explain overlay on live unassigned shard.
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayDetail || !strings.Contains(m.View().Content, "SINGLE_NODE_REPLICA") {
		t.Fatalf("expected live shard explain overlay, got:\n%s", m.View().Content)
	}
}
