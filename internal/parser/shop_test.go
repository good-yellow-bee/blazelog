package parser

import (
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// Every entry of these tests happened at this moment.
var happened = time.Date(2026, 12, 22, 19, 50, 4, 0, time.UTC)

func TestShopLogs(t *testing.T) {
	tests := []struct {
		name, typ, text, message, trace string
		level                           models.LogLevel
		fields                          map[string]any
	}{
		{"magento channel with a hyphen", "magento", "[2026-12-22T19:50:04.1+00:00] my-module.ERROR: boom [] []", "boom", "", models.LevelError,
			map[string]any{"channel": "my-module", "magento_level": "ERROR"}},
		{"magento without a zone", "magento", "[2026-12-22 20:50:04] main.ERROR: boom [] []", "boom", "", models.LevelError, nil},
		{"prestashop 8", "prestashop", "[2026-12-22 20:50:04] app.CRITICAL: boom [] []", "boom", "", models.LevelFatal,
			map[string]any{"prestashop_level": "CRITICAL"}},
		{"prestashop 9", "prestashop", "[2026-12-22T20:50:04.405560+01:00] app.ERROR: boom [] []", "boom", "", models.LevelError, nil},
		{"prestashop exception file", "prestashop", "*ERROR* \tv8.2.9\t2026/12/22 - 20:50:04: Zaż&oacute;łć\nsecond at line 2 in file src/a b.php",
			"Zażółć", "second at line 2 in file src/a b.php", models.LevelError,
			map[string]any{"prestashop_version": "8.2.9", "exception_file": "src/a b.php", "exception_line": 2}},
		{"shopware", "shopware", `[2026-12-22T19:50:04.1+00:00] request.CRITICAL: Uncaught "with {"a":[]}" at x.php line 5 {"exception":"[object] (App\\Boom(code: 0): with {\"a\":[]} at /srv/x.php:5)\n[previous exception] [object] (PDOException(code: 42S02): gone at /srv/y.php:6)"} []`,
			`Uncaught "with {"a":[]}" at x.php line 5`, "[previous exception] [object] (PDOException(code: 42S02): gone at /srv/y.php:6)", models.LevelFatal,
			map[string]any{"exception_class": `App\Boom`, "exception_file": "/srv/x.php", "exception_line": 5, "shopware_level": "CRITICAL", "extra": nil}},
		{"shopware with real line breaks", "shopware", "[2026-12-22T19:50:04.1+00:00] app.ERROR: one\ntwo {\"exception\":\"[object] (Boom(code: 0): one\ntwo at /srv/x.php:5)\"} {\"url\":\"/\"}",
			"one", "two", models.LevelError, map[string]any{"exception_class": "Boom", "exception_file": "/srv/x.php"}},
		{"shopware as JSON", "shopware", `{"message":"boom","context":{"exception":{"class":"Boom","file":"/srv/x.php:5"}},"level":400,"level_name":"ERROR","channel":"app","datetime":"2026-12-22T19:50:04.1+00:00","extra":{}}`,
			"boom", "", models.LevelError, map[string]any{"exception_class": "Boom", "exception_file": "/srv/x.php", "exception_line": 5}},
		{"woocommerce", "woocommerce", `2026-12-22T19:50:04+00:00 CRITICAL Uncaught Boom in /srv/x.php:3 CONTEXT: {"error":{"line":3},"backtrace":["#0 /srv/y.php(1): a()","#1 {main}"]}`,
			"Uncaught Boom in /srv/x.php:3", "#0 /srv/y.php(1): a()\n#1 {main}", models.LevelFatal, map[string]any{"php_file": "/srv/x.php", "php_line": "3"}},
		{"woocommerce with line breaks", "woocommerce", "2026-12-22T19:50:04+00:00 ERROR Płatność odrzucona\ndruga CONTEXT: {\"order_id\":12}", "Płatność odrzucona", "druga", models.LevelError, nil},
		{"woocommerce with broken JSON", "woocommerce", `2026-12-22T19:50:04+00:00 NOTICE x CONTEXT: {"a":"b"c"}`, "x", "", models.LevelInfo,
			map[string]any{"context_text": `{"a":"b"c"}`, "context": nil}},
		{"wordpress in the shop's zone", "wordpress", "[22-Dec-2026 20:50:04 Europe/Warsaw] PHP Fatal error:  one\ntwo in /srv/x.php:3\nStack trace:\n#0 {main}",
			"one", "two in /srv/x.php:3\nStack trace:\n#0 {main}", models.LevelFatal, map[string]any{"php_file": "/srv/x.php", "timezone": "Europe/Warsaw"}},
		{"wordpress with an offset", "wordpress", "[22-Dec-2026 20:50:04 +01:00] WordPress database error x", "WordPress database error x", "", models.LevelError, nil},
		{"wordpress with a short zone name", "wordpress", "[22-Dec-2026 14:50:04 EST] PHP Warning:  x", "x", "", models.LevelWarning, nil},
		{"php", "php", "[22-Dec-2026 20:50:04 Europe/Warsaw] PHP Warning:  x in /srv/x.php on line 5", "x in /srv/x.php on line 5", "", models.LevelWarning,
			map[string]any{"php_file": "/srv/x.php", "php_line": "5"}},
		{"php own message", "php", "[22-Dec-2026 19:50:04 UTC] mine", "mine", "", models.LevelUnknown, nil},
		{"fpm log", "php", "[22-Dec-2026 20:50:04] NOTICE: fpm is running, pid 1", "fpm is running, pid 1", "", models.LevelInfo, nil},
		{"fpm worker output", "php", `[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  x in /srv/x.php:3"`,
			"x in /srv/x.php:3", "", models.LevelFatal, map[string]any{"pool": "www", "php_file": "/srv/x.php"}},
		{"fpm access", "php", `192.0.2.1 -  22/Dec/2026:19:50:04 +0000 "GET /err.php" 500`, "GET /err.php 500", "", models.LevelError,
			map[string]any{"status": 500, "request_uri": "/err.php"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := parseEntry(t, mustNew(t, tt.typ, warsaw), tt.text)
			if string(entry.Type) != tt.typ || entry.Level != tt.level {
				t.Errorf("got %s %s, want %s %s", entry.Type, entry.Level, tt.typ, tt.level)
			}
			if !entry.Timestamp.Truncate(time.Second).Equal(happened) {
				t.Errorf("time = %s, want %s", entry.Timestamp, happened)
			}
			if entry.Message != tt.message {
				t.Errorf("message = %q, want %q", entry.Message, tt.message)
			}
			if got := entry.GetFieldString("stack_trace"); got != tt.trace {
				t.Errorf("stack_trace = %q, want %q", got, tt.trace)
			}
			checkFields(t, entry, tt.fields)
		})
	}
}

func TestFPMOutputWithoutTimeGetsTheTimeOfReading(t *testing.T) {
	p := mustNew(t, "php", nil)
	entry := parseEntry(t, p, "NOTICE: PHP message: PHP Fatal error:  one\nERROR: two\nStack trace:\n#0 {main}")
	if time.Since(entry.Timestamp).Abs() > time.Minute || entry.Level != models.LevelFatal || entry.Message != "one" {
		t.Errorf("got %s %s %q", entry.Timestamp, entry.Level, entry.Message)
	}
	if p.(MultiLineParser).IsStartOfEntry("ERROR: two") {
		t.Error("a line of a message starts an entry")
	}
}

func TestUnknownZoneNameCountsAsNone(t *testing.T) {
	entry := parseEntry(t, mustNew(t, "wordpress", warsaw), "[22-Dec-2026 20:50:04 XYZ] PHP Warning:  x")
	if !entry.Timestamp.Equal(happened) || entry.GetFieldString("timezone") != "XYZ" {
		t.Errorf("got %s, zone %v", entry.Timestamp, entry.Fields["timezone"])
	}
}

func TestOriginOfException(t *testing.T) {
	tests := []struct{ name, text, class, file string }{
		{"monolog 1 with previous", "[object] (A\\B(code: 0): x at /a.php:17, C(code: 0): y at /b.php:9)", "A\\B", "/a.php"},
		{"message with a place", "[object] (A(code: 0): failed at 12 at /a.php:17)", "A", "/a.php"},
		{"message with brackets", "[object] (A(code: 0): f() at /x.php:1) at /a.php:17)", "A", "/a.php"},
		{"with a trace", "[object] (A(code: 0): x at /a.php:17)\n[stacktrace]\n#0 /c.php(3): f()", "A", "/a.php"},
		{"other text", "something at /a.php:17", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := models.NewLogEntry()
			setOrigin(entry, tt.text)
			if entry.GetFieldString("exception_class") != tt.class || entry.GetFieldString("exception_file") != tt.file {
				t.Errorf("got %v %v", entry.Fields["exception_class"], entry.Fields["exception_file"])
			}
		})
	}
}

func TestContextSearchEndsOnHostileText(t *testing.T) {
	text := "[2026-12-22T19:50:04+00:00] app.ERROR: " + strings.Repeat(` {"a":`, 10_000)
	start := time.Now()
	parseEntry(t, mustNew(t, "shopware", nil), text)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}
