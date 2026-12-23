package agent

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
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
	c, err := NewCollector(&src, nil, nil)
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
		c, err := NewCollector(&SourceConfig{Name: "shop", Type: "magento", Path: path, Masking: masking}, nil, nil)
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

var boundaryCanaries = map[string]string{
	"email":    "jan.kowalski@example.com",
	"phone":    "+48 601 234 567",
	"ip":       "203.0.113.77",
	"order":    "order #000000123",
	"token":    "Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD",
	"password": "password=hunter2-canary-secret",
	"card":     "4111 1111 1111 1111",
	"postcode": "00-950 Warszawa",
	"long":     strings.Repeat("a.very.long.name.", 6) + "x@example.com",
}

// No part of a value longer than 4 bytes may stay where text is cut.
func assertNoPart(t *testing.T, where, value, text string) {
	t.Helper()
	if _, after, ok := strings.Cut(value, "="); ok {
		value = after // the name of a secret stays
	}
	value = strings.TrimPrefix(value, "order #")
	if i := strings.Index(text, value[:5]); i >= 0 {
		t.Errorf("%s: a part of %q stayed: %q", where, value, text[i:min(len(text), i+60)])
	}
}

func TestMaskingAtTheCut(t *testing.T) {
	t.Parallel()
	const room = MaxEntryBytes - cutMarkBytes
	starts := map[string]string{
		"one line":     "[2026-12-22T10:00:00+00:00] main.ERROR: ",
		"not parsed":   "no format at all: ",
		"in the trace": "[2026-12-22T10:00:00+00:00] main.ERROR: boom\n#0 ",
	}
	for start, head := range starts {
		for kind, value := range boundaryCanaries {
			t.Run(start+" "+kind, func(t *testing.T) {
				t.Parallel()
				var content strings.Builder
				// Values before, across and behind the place of the cut, and at the reader's own limit.
				ends := []int{room - 1, room, room + 1, room + len(value)/2, room + len(value) - 1, MaxEntryBytes + 3, maxLineBytes + 5}
				for _, end := range ends {
					pad := end - len(head) - len(value)
					content.WriteString(head + strings.Repeat("pad ", pad/4) + strings.Repeat(" ", pad%4) + value + strings.Repeat(" more", 500) + "\n")
				}
				entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, content.String())
				if len(entries) != len(ends) {
					t.Fatalf("got %d entries, want %d", len(entries), len(ends))
				}
				for i, e := range entries {
					if start == "not parsed" && e.Level != models.LevelUnknown {
						t.Errorf("level %q, want unknown", e.Level)
					}
					if len(e.Raw) > MaxEntryBytes || len(e.Raw) < room-200 || !strings.HasSuffix(e.Raw, "bytes left out]") {
						t.Errorf("raw has %d bytes and ends with %q", len(e.Raw), e.Raw[len(e.Raw)-40:])
					}
					text := e.Message
					if start == "in the trace" {
						text = e.GetFieldString("stack_trace")
					}
					if !strings.HasSuffix(text, "bytes left out]") {
						t.Errorf("no mark on the cut text: %q", text[max(0, len(text)-40):])
					}
					where := kind + " ending at " + strconv.Itoa(ends[i])
					assertNoPart(t, where+" in raw", value, e.Raw)
					assertNoPart(t, where+" in text", value, text)
				}
			})
		}
	}
}

func TestEntryOfUnknownLevelIsMasked(t *testing.T) {
	t.Parallel()
	const canaries = "jan.kowalski@example.com +48 601 234 567 203.0.113.7 order #000000123 " +
		"Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD password=hunter2 4111 1111 1111 1111"
	for _, typ := range []string{"magento", "prestashop", "wordpress", "nginx", "apache"} {
		entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: typ}, "?? "+canaries+"\n")
		if len(entries) != 1 || entries[0].Level != models.LevelUnknown {
			t.Fatalf("%s: got %+v, want one entry of unknown level", typ, entries)
		}
		data, err := marshalEntry(ToProtoLogEntry(entries[0]))
		if err != nil {
			t.Fatal(err)
		}
		for _, canary := range []string{
			"jan.kowalski", "601 234", "203.0.113.7", "000000123", "Zq3xK9pL2mN8", "hunter2", "4111 1111",
		} {
			if strings.Contains(string(data), canary) {
				t.Errorf("%s: %q reaches the disk: %q", typ, canary, entries[0].Raw)
			}
		}
	}

	// The first line looks like an entry, but is not understood: its trace is a field of its own.
	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"},
		"[2026-01-02T03:04:05+00:00] no level\n#0 /app/a.php(1): pay('"+canaries+"')\n")
	if len(entries) != 1 || entries[0].Level != models.LevelUnknown {
		t.Fatalf("got %+v, want one entry of unknown level", entries)
	}
	if trace := entries[0].GetFieldString("stack_trace"); !strings.Contains(trace, "/app/a.php(1)") || strings.Contains(trace, "jan.kowalski") {
		t.Errorf("trace: %q", trace)
	}
}

func TestMaskedTextStaysInItsLimit(t *testing.T) {
	t.Parallel()
	m, err := privacy.New([]privacy.CustomPattern{{Name: "x", Pattern: `\bx\b`, Replacement: "[much longer]"}})
	if err != nil {
		t.Fatal(err)
	}
	text := "[2026-12-22T10:00:00+00:00] main.ERROR: " + strings.Repeat("x ", 20000)
	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento", Masker: m}, text+"\n#0 "+strings.Repeat("x ", 10000)+"\n")
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	for name, got := range map[string]string{"raw": e.Raw, "message": e.Message, "trace": e.GetFieldString("stack_trace")} {
		if len(got) > MaxEntryBytes || !strings.HasSuffix(got, "bytes left out]") {
			t.Errorf("%s has %d bytes", name, len(got))
		}
	}
}

func TestMaskingAtTheCutOfALineThatShrinks(t *testing.T) {
	t.Parallel()
	const head = "[2026-12-22T10:00:00+00:00] main.ERROR: "
	for _, junk := range []int{200, 1100, 5000} { // a run of invalid bytes becomes one character
		for kind, value := range boundaryCanaries {
			pad := maxLineBytes - len(head) - junk - len(value)/2 - 1
			line := head + strings.Repeat("\xff", junk) + strings.Repeat("p", pad) + " " + value + strings.Repeat(" more", 500) + "\n"
			for name, content := range map[string]string{"alone": line, "with a trace": line + "#0 second line\n"} {
				entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, content)
				if len(entries) != 1 {
					t.Fatalf("got %d entries, want 1", len(entries))
				}
				where := kind + " " + name + " after " + strconv.Itoa(junk)
				assertNoPart(t, where, value, entries[0].Raw)
				assertNoPart(t, where, value, entries[0].Message)
			}
		}
	}
}

func TestMarkOnCutTextIsNotMasked(t *testing.T) {
	t.Parallel()
	const head = "[2026-12-22T10:00:00+00:00] main.ERROR: "
	long := strings.Repeat("a b ", 25000)
	for _, open := range []string{"Cookie: a=b; ", `{"password":"`, `{"token":{"x":"`, "address: "} {
		for name, start := range map[string]string{"message": head + "x ", "trace": head + "boom\n#0 "} {
			entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, start+open+long+"\n")
			if len(entries) != 1 {
				t.Fatalf("got %d entries, want 1", len(entries))
			}
			text := entries[0].Message
			if name == "trace" {
				text = entries[0].GetFieldString("stack_trace")
			}
			for _, got := range []string{entries[0].Raw, text} {
				if !strings.HasSuffix(got, " bytes left out]") || strings.Count(got, "[cut by blazelog: ") != 1 || strings.Contains(got, "a b a b") {
					t.Errorf("%s in %s: ends with %q", open, name, got[max(0, len(got)-80):])
				}
			}
		}
	}
}

func TestCutLineFullOfValuesKeepsItsText(t *testing.T) {
	t.Parallel()
	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"},
		"[2026-12-22T10:00:00+00:00] main.ERROR: "+strings.Repeat("jan@example.com,", 5000)+"\n")
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if e := entries[0]; e.Level != models.LevelError || strings.Count(e.Message, privacy.Email) < 4000 || strings.Contains(e.Raw, "jan@") {
		t.Errorf("level %q, %d addresses left", e.Level, strings.Count(e.Message, privacy.Email))
	}
}

func TestCutLineOfInvalidBytesIsKept(t *testing.T) {
	t.Parallel()
	const head = "[2026-12-22T10:00:00+00:00] main.ERROR: "
	junk := strings.Repeat("\xff", 70000)
	for _, line := range []string{
		head + "database lost " + junk,
		head + junk[:66000] + strings.Repeat(" more text", 500),
	} {
		entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, head+"before\n"+line+"\n#0 frame\n")
		if len(entries) != 2 {
			t.Fatalf("%.60q: got %d entries", line, len(entries))
		}
		if e := entries[1]; e.Level != models.LevelError || !strings.HasPrefix(e.Raw, head) || !strings.Contains(e.Raw, "[cut by blazelog: ") {
			t.Errorf("%.60q: level %q, raw %.120q", line, e.Level, e.Raw)
		}
	}

	entries := collectWithConfig(t, SourceConfig{Name: "shop", Type: "magento"}, junk+"\n")
	if len(entries) != 1 || entries[0].Level != models.LevelUnknown || !strings.HasSuffix(entries[0].Raw, "bytes left out]") {
		t.Errorf("got %+v", entries)
	}
}

func TestMaskingWebServerFields(t *testing.T) {
	t.Parallel()
	const query = "?email=jan.kowalski@example.com&token=Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD&password=hunter2&order_id=000000123"
	for _, tt := range []struct {
		typ, line string
		want      map[string]string
	}{
		{"nginx", `203.0.113.7 - - [22/Dec/2026:22:10:49 +0000] "GET /pay` + query + ` HTTP/1.1" 502 157 "https://shop.example.com/a` + query +
			`" "curl/7.74.0" "203.0.113.8, 2001:db8::7" 0.250`,
			map[string]string{"remote_addr": "[ip]", "http_x_forwarded_for": "[ip], [ip]", "method": "GET"}},
		{"nginx", `203.0.113.7 - - [22/Dec/2026:22:10:49 +0000] "jan.kowalski@example.com password=hunter2" 400 157 "-" "-"`,
			map[string]string{"request": "[email] password=[secret]"}},
		{"nginx-error", `2026/12/22 22:10:49 [error] 24#24: *1 open() "/var/www/a" failed (2: No such file or directory), client: 203.0.113.7, server: shop.example.com, request: "GET /pay` +
			query + ` HTTP/1.1", upstream: "http://203.0.113.8:80/pay` + query + `", host: "shop.example.com"`,
			map[string]string{"client": "[ip]", "server": "shop.example.com"}},
		{"apache", `2001:db8::7 - jan.kowalski@example.com [22/Dec/2026:22:10:49 +0000] "POST /pay` + query + ` HTTP/1.1" 500 12 "https://shop.example.com/a` + query + `" "x"`,
			map[string]string{"remote_host": "[ip]", "remote_user": "[email]"}},
		{"apache-error", `[Tue Dec 22 22:10:45.642828 2026] [cgid:error] [pid 23:tid 28] [client 203.0.113.7:45614] AH01215: mail to jan.kowalski@example.com failed, referer: https://shop.example.com/a` + query,
			map[string]string{"client_ip": "[ip]", "client": "[ip]:45614"}},
		{"apache-error", `[Tue Dec 22 22:10:45.642828 2026] [cgid:error] [pid 23:tid 28] [client 2001:db8::7:45614] AH01215: failed`,
			map[string]string{"client_ip": "[ip]", "client": "[ip]:45614"}},
	} {
		for _, typ := range []string{tt.typ, "auto"} {
			entries := collectWithConfig(t, SourceConfig{Name: "web", Type: typ}, tt.line+"\n")
			if len(entries) != 1 || entries[0].Level == models.LevelUnknown {
				t.Fatalf("%s: got %+v", typ, entries)
			}
			e := entries[0]
			for field, want := range tt.want {
				if typ == "auto" && e.GetFieldString("remote_addr") != "" {
					break // nginx and Apache write the same access line, the names differ
				}
				if got := e.GetFieldString(field); got != want {
					t.Errorf("%s: %s = %q, want %q", typ, field, got, want)
				}
			}
			data, err := marshalEntry(ToProtoLogEntry(e))
			if err != nil {
				t.Fatal(err)
			}
			for _, canary := range []string{"jan.kowalski", "203.0.113", "2001:db8", "000000123", "Zq3xK9pL2mN8", "hunter2"} {
				if strings.Contains(string(data), canary) {
					t.Errorf("%s: %q stayed in %+v", typ, canary, e)
				}
			}
		}
	}
}
