package samples

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// kept matches what a developer needs to find the fault: PHP files with their line, and class names.
var kept = regexp.MustCompile(`[\w./-]+\.php(?:\(\d+\)|:\d+| on line \d+| line \d+)?|\bline \d+|[A-Z]\w*(?:\\+[A-Z]\w*)+`)

var keptFields = []string{"exception_class", "exception_file", "exception_line", "php_file", "php_line",
	"prestashop_version", "stack_frame_count", "channel", "status"}

func TestSamplesMaskedKeepTheOrigin(t *testing.T) {
	files, err := filepath.Glob("*.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(strings.TrimSuffix(file, ".txt") + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var want expected
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		plain := collect(t, want.Type, want.Zone, file, false)
		masked := collect(t, want.Type, want.Zone, file, true)
		if len(plain) != len(masked) {
			t.Fatalf("%s: %d entries, %d with masking", file, len(plain), len(masked))
		}
		for i, p := range plain {
			m := masked[i]
			if p.Level != m.Level {
				t.Errorf("%s: level %q became %q", file, p.Level, m.Level)
			}
			for _, key := range keptFields {
				if a, b := fmt.Sprint(p.Fields[key]), fmt.Sprint(m.Fields[key]); a != b {
					t.Errorf("%s: %s %s became %s", file, key, a, b)
				}
			}
			trace := func(v any) string { s, _ := v.(string); return s }
			for _, text := range [][2]string{{p.Raw, m.Raw}, {p.Message, m.Message}, {trace(p.Fields["stack_trace"]), trace(m.Fields["stack_trace"])}} {
				if a, b := kept.FindAllString(text[0], -1), kept.FindAllString(text[1], -1); !slices.Equal(a, b) {
					t.Errorf("%s: %q became %q", file, a, b)
				}
			}
		}
		lines := strings.Split(strings.ReplaceAll(string(readFile(t, file)), "\r\n", "\n"), "\n")
		for _, w := range want.Entries {
			if w.Time == nil { // the time of reading differs between two reads
				continue
			}
			i := slices.IndexFunc(plain, func(e *models.LogEntry) bool {
				head, _, _ := strings.Cut(e.Raw, "\n")
				return head == lines[w.Lines[0]-1]
			})
			if i >= 0 && !plain[i].Timestamp.Equal(masked[i].Timestamp) {
				t.Errorf("%s: time %s became %s", file, plain[i].Timestamp, masked[i].Timestamp)
			}
		}
	}
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMaskingRemovesCustomerData(t *testing.T) {
	const (
		mail = "jan.kowalski@example.com"
		ip   = "203.0.113.9"
		pass = "hunter2"
	)
	monolog := `[2026-12-22T19:50:04.1+00:00] app.ERROR: mail to ` + mail + ` from ` + ip +
		` {"exception":"[object] (App\\Mail\\Failed(code: 0): no ` + mail + ` at /srv/src/Mail.php:5)","remote_addr":"` + ip +
		`","client_ip":"` + ip + `","password":"` + pass + `","firstname":"Zbigniew"} []`
	tests := []struct{ typ, line, keep string }{
		{"magento", monolog, "/srv/src/Mail.php"},
		{"prestashop", monolog, "/srv/src/Mail.php"},
		{"shopware", monolog, "/srv/src/Mail.php"},
		{"woocommerce", `2026-12-22T19:50:04+00:00 ERROR mail to ` + mail + ` in /srv/x.php:3 CONTEXT: {"remote_addr":"` + ip + `","password":"` + pass + `","firstname":"Zbigniew"}`, "/srv/x.php"},
		{"woocommerce", `2026-12-22T19:50:04+00:00 ERROR x in /srv/x.php:3 CONTEXT: {"email":"` + mail + `","password":"` + pass + `","ip":"` + ip + `"`, "/srv/x.php"},
		{"wordpress", `[22-Dec-2026 19:50:04 UTC] PHP Warning:  no ` + mail + ` from ` + ip + ` in /srv/x.php on line 5`, "/srv/x.php"},
		{"php", `[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  no ` + mail + ` in /srv/x.php:3"`, "/srv/x.php"},
		{"php", ip + ` -  22/Dec/2026:19:50:04 +0000 "GET /err.php?email=` + mail + `" 500`, "/err.php"},
		{"nginx", `2026/12/22 19:50:04 [error] 7#7: *1 FastCGI sent in stderr: "no ` + mail + `" while reading, client: ` + ip + `, server: shop.example.com, request: "GET /err.php?email=` + mail + ` HTTP/1.1"`, "/err.php"},
		{"nginx", ip + ` - - [22/Dec/2026:19:50:04 +0000] "GET /err.php?email=` + mail + ` HTTP/1.1" 500 5 "-" "-"`, "/err.php"},
	}
	for i, tt := range tests {
		file := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(file, []byte(tt.line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		entries := collect(t, tt.typ, "", file, true)
		if len(entries) != 1 {
			t.Fatalf("case %d %s: %d entries", i, tt.typ, len(entries))
		}
		got, err := json.Marshal(entries[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{mail, "jan.kowalski", ip, pass, "Zbigniew"} {
			if strings.Contains(string(got), secret) {
				t.Errorf("case %d %s: %q is left in %s", i, tt.typ, secret, got)
			}
		}
		if !strings.Contains(string(got), tt.keep) {
			t.Errorf("case %d %s: %q is gone from %s", i, tt.typ, tt.keep, got)
		}
	}
}
