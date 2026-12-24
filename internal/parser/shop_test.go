package parser

import (
	"reflect"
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
		{"magento without a zone", "magento", "[2026-12-22 19:50:04] main.ERROR: boom [] []", "boom", "", models.LevelError, nil},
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
			"one\ntwo", "", models.LevelError, map[string]any{"exception_class": "Boom", "exception_file": "/srv/x.php"}},
		{"magento exception", "magento", `[2026-12-22T19:50:04.1+00:00] main.CRITICAL: No such entity {"exception":"[object] (Magento\\Framework\\Exception\\NoSuchEntityException(code: 0): No such entity at /srv/a.php:50)"} []`,
			"No such entity", "", models.LevelFatal,
			map[string]any{"exception_class": `Magento\Framework\Exception\NoSuchEntityException`, "exception_file": "/srv/a.php", "exception_line": 50, "is_exception": true}},
		{"magento exception with line breaks", "magento", "[2026-12-22T19:50:04.1+00:00] main.CRITICAL: one\n\nthree {\"exception\":\"[object] (Boom(code: 0): one\n\nthree at /srv/a.php:5)\n[previous exception] [object] (Inner(code: 0): x at /srv/b.php:6)\"} []",
			"one\n\nthree", "[previous exception] [object] (Inner(code: 0): x at /srv/b.php:6)", models.LevelFatal,
			map[string]any{"exception_class": "Boom", "exception_file": "/srv/a.php", "exception_line": 5}},
		{"magento 2.3 exception", "magento", `[2026-12-22 19:50:04] main.CRITICAL: one {"exception":"[object] (Boom(code: 0): one at /srv/a.php:5, Inner(code: 0): x at /srv/b.php:6)"} []`,
			"one", "", models.LevelFatal, map[string]any{"exception_class": "Boom", "exception_file": "/srv/a.php", "exception_line": 5}},
		{"magento exception written as text", "magento", "[2026-12-22T19:50:04.1+00:00] main.CRITICAL: Boom: one\ntwo in /srv/a.php:5\nStack trace:\n#0 {main} [] []",
			"Boom: one\ntwo in /srv/a.php:5", "Stack trace:\n#0 {main}", models.LevelFatal, nil},
		{"magento trace after the context", "magento", "[2026-12-22T19:50:04.1+00:00] main.CRITICAL: one {\"id\":7} []\n#0 {main}",
			"one", "#0 {main}", models.LevelFatal, nil},
		{"magento other text with line breaks", "magento", "[2026-12-22T19:50:04.1+00:00] main.ERROR: Array\n(\n) [] []", "Array", "(\n)", models.LevelError, nil},
		{"magento exception cut by the agent", "magento", "[2026-12-22T19:50:04.1+00:00] main.CRITICAL: one {\"exception\":\"[object] (A\\\\Boom(code: 0): one at /srv/a.php:5)\n[stacktrace]\n#0 /srv/b.php(1) [cut by blazelog: 9 bytes left out]",
			"one", "[stacktrace]\n#0 /srv/b.php(1) [cut by blazelog: 9 bytes left out]", models.LevelFatal,
			map[string]any{"exception_class": `A\Boom`, "exception_file": "/srv/a.php", "exception_line": 5}},
		{"prestashop exception", "prestashop", `[2026-12-22 20:50:04] app.CRITICAL: Uncaught "one" at x.php line 5 {"exception":"[object] (App\\Boom(code: 0): one at /srv/x.php:5)","command":"c"} []`,
			`Uncaught "one" at x.php line 5`, "", models.LevelFatal, map[string]any{"exception_class": `App\Boom`, "exception_file": "/srv/x.php", "exception_line": 5}},
		{"shopware with a list as context", "shopware", "[2026-12-22T19:50:04.1+00:00] app.ERROR: boom [true,null] []", "boom", "", models.LevelError, nil},
		{"shopware exception path with space", "shopware", `[2026-12-22T19:50:04.1+00:00] request.CRITICAL: Uncaught PHP Exception RuntimeException: "boom" at jaźń.php line 1 {"exception":"[object] (RuntimeException(code: 0): boom at /var/www/html/var/cache/zażółć gęślą/jaźń.php:1)"} []`,
			`Uncaught PHP Exception RuntimeException: "boom" at jaźń.php line 1`, "", models.LevelFatal,
			map[string]any{"exception_class": "RuntimeException", "exception_file": "/var/www/html/var/cache/zażółć gęślą/jaźń.php", "exception_line": 1}},
		{"shopware as JSON", "shopware", `{"message":"boom","context":{"exception":{"class":"Boom","file":"/srv/x.php:5"}},"level":400,"level_name":"ERROR","channel":"app","datetime":"2026-12-22T19:50:04.1+00:00","extra":{}}`,
			"boom", "", models.LevelError, map[string]any{"exception_class": "Boom", "exception_file": "/srv/x.php", "exception_line": 5}},
		{"woocommerce", "woocommerce", `2026-12-22T19:50:04+00:00 CRITICAL Uncaught Boom in /srv/x.php:3 CONTEXT: {"error":{"line":3},"backtrace":["#0 /srv/y.php(1): a()","#1 {main}"]}`,
			"Uncaught Boom in /srv/x.php:3", "#0 /srv/y.php(1): a()\n#1 {main}", models.LevelFatal, map[string]any{"php_file": "/srv/x.php", "php_line": "3"}},
		{"woocommerce with line breaks", "woocommerce", "2026-12-22T19:50:04+00:00 ERROR Płatność odrzucona\ndruga CONTEXT: {\"order_id\":12}", "Płatność odrzucona", "druga", models.LevelError, nil},
		{"woocommerce with broken JSON", "woocommerce", `2026-12-22T19:50:04+00:00 NOTICE x CONTEXT: {"a":"b [cut by blazelog: 5 bytes left out]`, "x", "", models.LevelInfo,
			map[string]any{"context_text": `{"a":"b [cut by blazelog: 5 bytes left out]`, "context": nil}},
		{"woocommerce with the word in the message", "woocommerce", `2026-12-22T19:50:04+00:00 ERROR Word CONTEXT: in text CONTEXT: {"a":1}`, "Word CONTEXT: in text", "", models.LevelError,
			map[string]any{"context_text": nil}},
		{"woocommerce with only the word", "woocommerce", "2026-12-22T19:50:04+00:00 ERROR Word CONTEXT: in text", "Word CONTEXT: in text", "", models.LevelError,
			map[string]any{"context_text": nil}},
		{"woocommerce 8 trace", "woocommerce", `2026-12-22T19:50:04+00:00 CRITICAL x CONTEXT: {"backtrace":["","#0 {main}"]}`, "x", "#0 {main}", models.LevelFatal, nil},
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
		{"fpm last output of a child", "php", `[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  x in /srv/x.php:3", pipe is closed`,
			"x in /srv/x.php:3", "", models.LevelFatal, nil},
		{"fpm wrapped trace", "php", `[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  Uncaught Boom: a "b" in /srv/x.php:3"
[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "Stack trace:"
[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "#0 /srv/x.php(6): deep('a "b"')"
[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "", pipe is closed`,
			`Uncaught Boom: a "b" in /srv/x.php:3`, "Stack trace:\n#0 /srv/x.php(6): deep('a \"b\"')", models.LevelFatal, map[string]any{"php_file": "/srv/x.php", "php_line": "3"}},
		{"fpm at debug level", "php", "[22-Dec-2026 20:50:04.333554] NOTICE: pid 9, fpm_children_make(), line 479: [pool www] child 21 started", "child 21 started", "", models.LevelInfo,
			map[string]any{"pool": "www"}},
		{"fpm alert", "php", "[22-Dec-2026 20:50:04] ALERT: [pool www] pm.max_children is wrong", "pm.max_children is wrong", "", models.LevelFatal, nil},
		{"shopware as JSON of Monolog 1", "shopware", `{"message":"boom","context":[],"level_name":"ERROR","channel":"app","datetime":{"date":"2026-12-22 20:50:04.000000","timezone_type":3,"timezone":"Europe/Warsaw"},"extra":{"id":7}}`,
			"boom", "", models.LevelError, nil},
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

func TestFPMWrappedLinesOfOneMessageStayTogether(t *testing.T) {
	const head = "[22-Dec-2026 22:12:48] WARNING: [pool www] child 11 said into stderr: "
	const first = head + `"NOTICE: PHP message: PHP Fatal error:  Uncaught Boom: one"`
	tests := []struct {
		name, first, line string
		starts            bool
	}{
		{"line of the message", first, head + `"two in /srv/x.php:2"`, false},
		{"empty line", first, head + `""`, false},
		{"a second later", first, strings.Replace(head, "48]", "49]", 1) + `"#0 {main}"`, false},
		{"text like a level", first, head + `"ERROR: two"`, false},
		{"debug level", "[22-Dec-2026 22:12:48.1] WARNING: pid 8, (null)(), line 0: [pool www] child 11 said into stderr: \"NOTICE: sapi_cgi_log_message(), line 632: PHP message: one\"",
			"[22-Dec-2026 22:12:48.2] WARNING: pid 8, (null)(), line 0: [pool www] child 11 said into stderr: \"two\"", false},
		{"next message", first, first, true},
		{"next message, debug level", first, head + `"NOTICE: sapi_cgi_log_message(), line 632: PHP message: x"`, true},
		{"next message with the process", first, "NOTICE: pid 8, sapi_cgi_log_message(), line 632: PHP message: x", true},
		{"message of the worker", first, head + `"NOTICE: Access to the script '/srv/x.txt' has been denied"`, true},
		{"record of the program", first, head + `"[2026-12-22T22:10:43+00:00] app.ERROR: boom"`, true},
		{"JSON of the program", first, head + `"{"message":"boom"}"`, true},
		{"clock set back", first, strings.Replace(head, "22:12:48]", "21:12:48]", 1) + `"two"`, true},
		{"later", first, strings.Replace(head, "48]", "50]", 1) + `"two"`, true},
		{"other worker", first, strings.Replace(head, "child 11", "child 12", 1) + `"two"`, true},
		{"PHP-FPM itself", first, "[22-Dec-2026 22:12:48] NOTICE: [pool www] child 11 started", true},
		{"after a text of the program", head + `"one"`, head + `"two"`, true},
		{"record of the program after an access line", `192.0.2.1 -  22/Dec/2026:19:50:04 +0000 "GET /a.php" 200`, "[2026-12-22T19:50:04+00:00] app.CRITICAL: x [] []", true},
		{"text after an access line", `192.0.2.1 -  22/Dec/2026:19:50:04 +0000 "GET /a.php" 200`, "payment failed", true},
		{"no open entry", "", head + `"two"`, true},
	}
	for _, typ := range []string{"php", "auto"} {
		p := mustNew(t, typ, nil).(MultiLineParser)
		for _, tt := range tests {
			if got := StartsEntry(p, tt.first, tt.line); got != tt.starts {
				t.Errorf("%s, %s: starts = %v", typ, tt.name, got)
			}
		}
	}
}

func TestMonologExceptionKeepsMessageAndTraceApart(t *testing.T) {
	const cut = " [cut by blazelog: 9 bytes left out]"
	const object = `"exception":"[object] (A\\Boom(code: 0): one at /srv/a.php:5)`
	dump := "Array\n(\n" + strings.Repeat("    [0] => a\n", 120) + ")"
	origin := map[string]any{"exception_class": `A\Boom`, "exception_file": "/srv/a.php", "exception_line": 5}
	tests := []struct {
		name, text, message, trace string
		fields                     map[string]any
	}{
		{"numbered lines in the message", "Failed rows:\n#1 bad sku\n#2 bad price {\"exception\":\"[object] (A\\\\Boom(code: 0): Failed rows:\n#1 bad sku\n#2 bad price at /srv/a.php:5)\n[stacktrace]\n#0 /srv/b.php(1): f()\n#1 {main}\n\"} []",
			"Failed rows:\n#1 bad sku\n#2 bad price", "[stacktrace]\n#0 /srv/b.php(1): f()\n#1 {main}", origin},
		{"dump of an array", dump + ` {"exception":"[object] (A\\Boom(code: 0): ` + dump + ` at /srv/a.php:5)","k":1} []`, dump, "", origin},
		{"dump without an exception", dump + "\n {\"id\":7} []", "Array", strings.TrimPrefix(dump, "Array\n"), map[string]any{"context": map[string]any{"id": 7.0}}},
		{"trace after the context", "one\ntwo {\"exception\":\"[object] (A\\\\Boom(code: 0): one\ntwo at /srv/a.php:5)\"} []\n#0 /a.php(1): f()\n#1 {main}",
			"one\ntwo", "#0 /a.php(1): f()\n#1 {main}", origin},
		{"message that starts like a frame", "#1 bad sku {" + object + `"} []`, "#1 bad sku", "", origin},
		{"cut behind the exception", "one {" + object + `","command":"xxxx` + cut, "one", "", origin},
		{"cut in the extra part", "one {" + object + `"} {"url":"xxxx` + cut, "one", "", origin},
		{"cut, exception not first", `one {"id":7,` + object + "\n[stacktrace]\n#0 /srv/b.php(1): A\\\\B->f(\\\"x\\\")" + cut, "one", "[stacktrace]\n#0 /srv/b.php(1): A\\B->f(\"x\")" + cut, origin},
		{"cut with a line break in the message", "one\ntwo {\"exception\":\"[object] (A\\\\Boom(code: 0): one\ntwo at /srv/a.php:5)\n[stacktrace]\n#0 /srv/b" + cut, "one\ntwo", "[stacktrace]\n#0 /srv/b" + cut, origin},
		{"cut, JSON in the message", "API said {\"code\":500}\nfor order 7 {" + object + "\n[stacktrace]\n#0 /srv/b" + cut, "API said {\"code\":500}\nfor order 7", "[stacktrace]\n#0 /srv/b" + cut, origin},
		{"other lines after the context", "one {" + object + "\"} []\nat Foo.bar (x.js:1)", "one", "at Foo.bar (x.js:1)", origin},
		{"message that starts with a number", "#100000123 is wrong\nStack trace:\n#0 {main} {" + object + `"} []`, "#100000123 is wrong", "Stack trace:\n#0 {main}", origin},
		{"line break at the end", `one {"exception":"[object] (A\\Boom(code: 0): one at /srv/a.php:5)\n\n"} []`, "one", "", origin},
		{"cut behind a dump of an array", dump + " {" + object + "\n[stacktrace]\n#0 /srv/b" + cut, dump, "[stacktrace]\n#0 /srv/b" + cut, origin},
		{"line after the context and its trace", "one {" + object + "\n[stacktrace]\n#0 /srv/b.php(1): f()\n\"} []\nPHP Warning: foo", "one", "[stacktrace]\n#0 /srv/b.php(1): f()\nPHP Warning: foo", origin},
		{"space after the context", "one {\"id\":7} \n#0 {main}", "one", "#0 {main}", map[string]any{"context": map[string]any{"id": 7.0}}},
		{"cut, two JSON values in the message", "API {\"order_id\":7} {\"b\":2}\nfor x {" + object + "\n[stacktrace]\n#0 /srv/b" + cut, "API {\"order_id\":7} {\"b\":2}\nfor x", "[stacktrace]\n#0 /srv/b" + cut, map[string]any{"extra": nil, "context": nil, "exception_class": `A\Boom`}},
		{"cut without a context", "one\nBody: {\"a\":1}\nmore text" + cut, "one", "Body: {\"a\":1}\nmore text" + cut, map[string]any{"context": nil}},
		{"cut in a line after the context", "one {\"id\":7} []\nPHP Warning: foo" + cut, "one", "PHP Warning: foo" + cut, map[string]any{"context": map[string]any{"id": 7.0}}},
		{"cut in the trace after the context", "one {\"id\":7} []\n#0 /srv/b.php(1): f()\n#1 /srv" + cut, "one", "#0 /srv/b.php(1): f()\n#1 /srv" + cut, map[string]any{"context": map[string]any{"id": 7.0}}},
		{"frames of debug_print_backtrace", "one\ntwo\n#1 A->b() called at [x.php:5]\n#2 C->d() called at [y.php:6] [] []", "one\ntwo", "#1 A->b() called at [x.php:5]\n#2 C->d() called at [y.php:6]", nil},
		{"cut inside an escape", `one {"exception":"[object] (Boom(code: 0): one \u01` + cut, "one", "", map[string]any{"is_exception": true, "exception_class": nil}},
		{"soap fault", `one {"exception":"[object] (SoapFault(code: 0 faultcode: HTTP detail: a (b)): one at /srv/a.php:5)"} []`, "one", "", map[string]any{"exception_class": "SoapFault", "exception_line": 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := strings.Split("[2026-12-22T19:50:04.1+00:00] main.CRITICAL: "+tt.text, "\n")
			entry, err := mustNew(t, "magento", nil).(MultiLineParser).ParseMultiLine(lines)
			if err != nil {
				t.Fatal(err)
			}
			if entry.Message != tt.message || entry.GetFieldString("stack_trace") != tt.trace {
				t.Errorf("message %q\ntrace %q", entry.Message, entry.GetFieldString("stack_trace"))
			}
			for key, want := range tt.fields {
				if got := entry.Fields[key]; !reflect.DeepEqual(got, want) {
					t.Errorf("%s = %v, want %v", key, got, want)
				}
			}
		})
	}
}

func TestLinesShareTheLimitOfContextTries(t *testing.T) {
	bad := strings.Repeat(" [1,", maxContextTries*6/10) // too many only for two lines together
	if _, context, _, _ := splitLinesAfterContext(bad + "]\none {\"id\":7} []\nx"); context != nil {
		t.Errorf("context = %v after %d tries", context, maxContextTries)
	}
	if _, context, _, _ := splitLinesAfterContext("a]\none {\"id\":7} []\nx"); context == nil {
		t.Error("no context on the second line")
	}
}

func TestContextOfHugeEntryIsNotRead(t *testing.T) {
	entry, err := mustNew(t, "magento", nil).Parse("[2026-12-22T19:50:04.1+00:00] main.ERROR: " + strings.Repeat("x", maxContextText) + ` {"id":7} []`)
	if err != nil {
		t.Fatal(err)
	}
	if context, found := entry.GetField("context"); found {
		t.Errorf("context = %v", context)
	}
}

func TestJSONWithoutLevelStartsNoEntry(t *testing.T) {
	p := mustNew(t, "magento", nil).(MultiLineParser)
	if p.IsStartOfEntry(`{"message":"Invalid token"}`) {
		t.Error("a dumped answer of an API starts an entry")
	}
	if !p.IsStartOfEntry(`{"message":"boom","context":{"x":"[cut by blazelog: 9 bytes left out]`) {
		t.Error("a record cut by the agent starts no entry")
	}
	if !p.IsStartOfEntry(`{"message":"boom","level":400,"level_name":"ERROR","channel":"app"}`) {
		t.Error("a record without context starts no entry")
	}
}

func TestAutoReadsShopTimesInTheZoneOfTheSource(t *testing.T) {
	entry := parseEntry(t, mustNew(t, "auto", warsaw), "[2026-12-22 20:50:04] app.CRITICAL: boom [] []")
	if !entry.Timestamp.Equal(happened) {
		t.Errorf("got %s", entry.Timestamp)
	}
}

func TestLinesAfterJSONRecordAreKept(t *testing.T) {
	entry, err := mustNew(t, "shopware", nil).(MultiLineParser).ParseMultiLine([]string{
		`{"message":"boom","context":{},"level_name":"ERROR","channel":"app","datetime":"2026-12-22T19:50:04+00:00"}`, "stray"})
	if err != nil {
		t.Fatal(err)
	}
	if got := entry.GetFieldString("stack_trace"); got != "stray" {
		t.Errorf("stack_trace = %q", got)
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
		{"message with code text", "[object] (A(code: 0): failed, B(code: 5) at /a.php:17)", "A", "/a.php"},
		{"message with digits and code text", "[object] (A(code: 0): row:12, B(code: 5) at /a.php:17)", "A", "/a.php"},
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
