package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

func boolPtr(b bool) *bool { return &b }

func collectWithConfig(t *testing.T, src SourceConfig, content string) []*models.LogEntry {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	src.Path = path
	c, err := NewCollector(src, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Stop()
	var entries []*models.LogEntry
	for e := range c.Entries() {
		entries = append(entries, e)
	}
	return entries
}

func TestMaskingOnByDefaultInCollector(t *testing.T) {
	t.Parallel()
	line := `[2026-12-22T10:00:00+00:00] main.ERROR: [request_id:a1b2c3d4e5f60718293a] Failed for jan.kowalski@example.com tel +48 601 234 567 from 203.0.113.7 order #000000123 card 4111 1111 1111 1111 token Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD {"password":"hunter2-secret","email":"jan.kowalski@example.com","file":"/var/www/Order.php","cc":4111111111111111} []` + "\n" +
		"Stack trace:\n#0 /var/www/Order.php(42): pay('jan.kowalski@example.com', 'hunter2')\n#1 {main}\n"

	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, line)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]

	// Leading request_id and file path stay
	if !strings.HasPrefix(e.Message, "[request_id:a1b2c3d4e5f60718293a]") {
		t.Errorf("request_id lost in message: %q", e.Message)
	}
	if got := e.GetFieldString("exception_file"); got != "/var/www/Order.php" {
		t.Errorf("exception_file = %q, want /var/www/Order.php", got)
	}

	// Structured JSON context parsed cleanly and masked
	ctxMap, ok := e.Fields["context"].(map[string]any)
	if !ok {
		t.Fatalf("context field missing or wrong type: %#v", e.Fields["context"])
	}
	if ctxMap["password"] != privacy.Secret {
		t.Errorf("context.password = %#v, want [secret]", ctxMap["password"])
	}
	if ctxMap["email"] != privacy.Email {
		t.Errorf("context.email = %#v, want [email]", ctxMap["email"])
	}
	if ctxMap["cc"] != privacy.Card {
		t.Errorf("context.cc = %#v, want [card]", ctxMap["cc"])
	}

	// No synthetic personal data anywhere in message, raw, or stack_trace
	trace := e.GetFieldString("stack_trace")
	for _, canary := range []string{
		"jan.kowalski@example.com", "601 234 567", "203.0.113.7",
		"000000123", "4111", "Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD", "hunter2-secret",
	} {
		if strings.Contains(e.Message, canary) {
			t.Errorf("message leaked %q: %q", canary, e.Message)
		}
		if strings.Contains(e.Raw, canary) {
			t.Errorf("raw leaked %q: %q", canary, e.Raw)
		}
		if strings.Contains(trace, canary) {
			t.Errorf("stack_trace leaked %q: %q", canary, trace)
		}
	}
}

func TestMaskingCanBeDisabledPerSource(t *testing.T) {
	t.Parallel()
	line := "[2026-12-22T10:00:00+00:00] main.ERROR: mail jan.kowalski@example.com [] []\n"
	entries := collectWithConfig(t, SourceConfig{Name: "raw-src", Type: "magento", Masking: boolPtr(false)}, line)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if !strings.Contains(entries[0].Message, "jan.kowalski@example.com") {
		t.Errorf("expected unmasked message when masking=false, got %q", entries[0].Message)
	}
}

func TestMaskingCustomPatternInCollector(t *testing.T) {
	t.Parallel()
	m, err := privacy.New([]privacy.CustomPattern{
		{Name: "tax-id", Pattern: `\bNIP-\d{10}\b`, Replacement: "[nip]"},
	})
	if err != nil {
		t.Fatal(err)
	}
	line := "[2026-12-22T10:00:00+00:00] main.ERROR: invoice NIP-1234567890 failed [] []\n"
	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento", Masker: m}, line)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if strings.Contains(entries[0].Message, "1234567890") || !strings.Contains(entries[0].Message, "[nip]") {
		t.Errorf("custom pattern not applied: %q", entries[0].Message)
	}
}

func TestMaskingNginxAccessURIAndIP(t *testing.T) {
	t.Parallel()
	line := `203.0.113.7 - - [22/Dec/2026:10:00:00 +0000] "GET /checkout?email=jan.kowalski@example.com&token=secret123 HTTP/1.1" 500 1234 "-" "Mozilla/5.0"` + "\n"
	entries := collectWithConfig(t, SourceConfig{Name: "nginx", Type: "nginx"}, line)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	if got := e.GetFieldString("remote_addr"); got != privacy.IP {
		t.Errorf("remote_addr = %q, want [ip]", got)
	}
	uri := e.GetFieldString("request_uri")
	for _, canary := range []string{"jan.kowalski@example.com", "secret123", "203.0.113.7"} {
		if strings.Contains(uri, canary) || strings.Contains(e.Message, canary) || strings.Contains(e.Raw, canary) {
			t.Errorf("leaked %q in uri=%q msg=%q raw=%q", canary, uri, e.Message, e.Raw)
		}
	}
}

func TestMaskingRunsBeforeTruncation(t *testing.T) {
	t.Parallel()
	// Place a secret right across the 64 KiB boundary in a multiline trace so naive cut-then-mask would halve it.
	pad := strings.Repeat("#0 /var/www/app.php(12): step()\n", 2040) // ~65280 bytes
	line := "[2026-12-22T10:00:00+00:00] main.ERROR: boom\n" + pad + "#99 jan.kowalski@example.com password=hunter2-boundary-secret\n"
	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, line)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	trace := e.GetFieldString("stack_trace")
	for _, leaked := range []string{"jan.kowalski", "hunter2-boundary"} {
		if strings.Contains(e.Raw, leaked) || strings.Contains(trace, leaked) {
			t.Errorf("secret %q leaked near truncation boundary", leaked)
		}
	}
}

func TestEntryIDDoesNotDependOnText(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "same.log")
	content := "[2026-12-22T10:00:00+00:00] main.ERROR: mail jan.kowalski@example.com [] []\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	readOne := func(masking *bool) *models.LogEntry {
		c, err := NewCollector(SourceConfig{Name: "shop", Type: "magento", Path: path, Masking: masking}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		defer c.Stop()
		return <-c.Entries()
	}

	masked := readOne(boolPtr(true))
	unmasked := readOne(boolPtr(false))
	if masked.Message == unmasked.Message {
		t.Fatal("expected different text when masking is on vs off")
	}
	idMasked := entryID("agent-1", masked.Position)
	idUnmasked := entryID("agent-1", unmasked.Position)
	if idMasked != idUnmasked {
		t.Errorf("entryID changed with masking: %s vs %s", idMasked, idUnmasked)
	}
}
