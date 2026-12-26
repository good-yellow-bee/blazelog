package parser

import (
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

var warsaw = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		panic(err)
	}
	return loc
}()

func mustNew(t *testing.T, name string, loc *time.Location) Parser {
	t.Helper()
	p, ok := New(name, &Options{Location: loc})
	if !ok {
		t.Fatalf("no parser for type %q", name)
	}
	return p
}

// parseEntry reads the lines of one entry the way the agent does.
func parseEntry(t *testing.T, p Parser, text string) *models.LogEntry {
	t.Helper()
	lines := strings.Split(text, "\n")
	multi, isMulti := p.(MultiLineParser)
	if isMulti && !multi.IsStartOfEntry(lines[0]) {
		t.Errorf("not the start of an entry: %q", lines[0])
	}
	var entry *models.LogEntry
	var err error
	if len(lines) > 1 {
		entry, err = multi.ParseMultiLine(lines)
	} else {
		entry, err = p.Parse(text)
	}
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	return entry
}

func checkFields(t *testing.T, entry *models.LogEntry, want map[string]any) {
	t.Helper()
	for field, value := range want {
		if got := entry.Fields[field]; got != value {
			t.Errorf("%s = %v, want %v", field, got, value)
		}
	}
}

func TestAccessLogs(t *testing.T) {
	const head = `192.0.2.1 - - [22/Dec/2026:20:50:04 +0100] `
	tests := []struct {
		name, typ, line, message string
		level                    models.LogLevel
		fields                   map[string]any
	}{
		{"nginx common", "nginx", head + `"GET /a HTTP/1.1" 200 5`, "GET /a 200", models.LevelInfo,
			map[string]any{"method": "GET", "request_uri": "/a", "status": 200, "body_bytes_sent": 5, "http_referer": nil}},
		{"nginx main", "nginx", head + `"GET /a HTTP/1.1" 500 5 "-" "curl/8" "198.51.100.7, 10.0.0.1"`, "GET /a 500", models.LevelError,
			map[string]any{"http_user_agent": "curl/8", "http_x_forwarded_for": "198.51.100.7, 10.0.0.1"}},
		{"nginx main without proxy", "nginx", head + `"GET /a HTTP/1.1" 500 5 "-" "curl/8" "-"`, "GET /a 500", models.LevelError,
			map[string]any{"http_x_forwarded_for": nil}},
		{"nginx with request time", "nginx", head + `"GET /a HTTP/1.1" 200 5 "-" "curl/8" 0.250`, "GET /a 200", models.LevelInfo,
			map[string]any{"request_time": 0.25}},
		{"nginx with other values", "nginx", head + `"GET /a HTTP/1.1" 200 5 "-" "curl/8" rt=0.1 uct="-"`, "GET /a 200", models.LevelInfo,
			map[string]any{"request_time": nil, "http_x_forwarded_for": nil}},
		{"nginx main, forwarded with ports", "nginx", head + `"GET /a HTTP/1.1" 200 5 "-" "curl/8" "unknown, [2001:db8::1]:49152"`, "GET /a 200", models.LevelInfo,
			map[string]any{"http_x_forwarded_for": "unknown, [2001:db8::1]:49152"}},
		{"nginx with another quoted value", "nginx", head + `"GET /a HTTP/1.1" 200 5 "-" "curl/8" "shop.example.com"`, "GET /a 200", models.LevelInfo,
			map[string]any{"http_x_forwarded_for": nil}},
		{"nginx without a size", "nginx", head + `"GET /a HTTP/1.1" 304 - "-" "curl/8"`, "GET /a 304", models.LevelInfo,
			map[string]any{"body_bytes_sent": 0}},
		{"nginx broken request", "nginx", head + `"\x16\x03\x01 a b" 400 157 "-" "-" "-"`, `\x16\x03\x01 a b 400`, models.LevelWarning,
			map[string]any{"request": `\x16\x03\x01 a b`, "method": nil}},
		{"nginx empty request", "nginx", head + `"" 400 0 "-" "-"`, "- 400", models.LevelWarning, nil},
		{"nginx space in address", "nginx", head + `"GET /a b HTTP/1.1" 404 5 "-" "-"`, "GET /a b 404", models.LevelWarning,
			map[string]any{"request_uri": "/a b"}},
		{"nginx user with space", "nginx", `192.0.2.1 - jan nowak [22/Dec/2026:20:50:04 +0100] "GET /a HTTP/1.1" 200 5`, "GET /a 200", models.LevelInfo,
			map[string]any{"remote_user": "jan nowak"}},
		{"apache quote in browser name", "apache", head + `"GET /a HTTP/1.1" 200 - "-" "x\"quoted\" ua"`, "GET /a 200", models.LevelInfo,
			map[string]any{"http_user_agent": `x"quoted" ua`, "bytes_sent": 0}},
		{"apache letters as codes", "apache", head + `"GET /a HTTP/1.1" 200 5 "-" "za\xc5\xbc\xc3\xb3\xc5\x82\xc4\x87"`, "GET /a 200", models.LevelInfo,
			map[string]any{"http_user_agent": "zażółć"}},
		{"apache broken request", "apache", head + `"GARBAGE" 400 527 "-" "-"`, "GARBAGE 400", models.LevelWarning, nil},
		{"apache with virtual host", "apache", "shop.example.com:80 " + head + `"GET /a HTTP/1.1" 200 5 "-" "curl/8"`, "GET /a 200", models.LevelInfo,
			map[string]any{"vhost": "shop.example.com:80", "remote_host": "192.0.2.1", "ident": nil, "remote_user": nil}},
		{"apache IPv6 client and user with space", "apache", `2001:db8::1 ident jan nowak [22/Dec/2026:20:50:04 +0100] "GET /a HTTP/1.1" 200 5`, "GET /a 200", models.LevelInfo,
			map[string]any{"vhost": nil, "remote_host": "2001:db8::1", "ident": "ident", "remote_user": "jan nowak"}},
		{"apache with an IPv6 virtual host", "apache", `[2001:db8::1]:443 192.0.2.1 - - [22/Dec/2026:20:50:04 +0100] "GET /a HTTP/1.1" 200 5 "-" "curl/8"`, "GET /a 200", models.LevelInfo,
			map[string]any{"remote_host": "192.0.2.1", "vhost": "[2001:db8::1]:443"}},
		{"apache without client address", "apache", `- - - [22/Dec/2026:20:50:04 +0100] "GET /a HTTP/1.1" 200 5 "-" "curl/8"`, "GET /a 200", models.LevelInfo,
			map[string]any{"remote_host": "-", "vhost": nil}},
		{"apache with byte counts", "apache", head + `"GET /a HTTP/1.1" 200 5 "-" "curl/8" 120 340`, "GET /a 200", models.LevelInfo, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The zone in the line wins over the setting.
			entry := parseEntry(t, mustNew(t, tt.typ, time.UTC), tt.line)
			if want := time.Date(2026, 12, 22, 19, 50, 4, 0, time.UTC); !entry.Timestamp.Equal(want) {
				t.Errorf("time = %s, want %s", entry.Timestamp, want)
			}
			if entry.Message != tt.message || entry.Level != tt.level {
				t.Errorf("got %q %s, want %q %s", entry.Message, entry.Level, tt.message, tt.level)
			}
			checkFields(t, entry, tt.fields)
		})
	}
}

func TestErrorLogs(t *testing.T) {
	const nginx = "2026/12/22 20:50:04 [error] 24#24: *1 "
	const apache = "[Tue Dec 22 20:50:04.271265 2026] [php:error] [pid 18:tid 19] "
	const phpTrace = "Stack trace:\n#0 /www/a.php(8): deep('Za\\xC5\\xBC')\n#1 {main}\n  thrown in /www/a.php on line 4"
	tests := []struct {
		name, typ, text, message, trace string
		fields                          map[string]any
	}{
		{"nginx one line", "nginx-error", nginx + "open() failed, client: 192.0.2.1, server: shop.example.com, request: \"GET / HTTP/1.1\"",
			"open() failed, client: 192.0.2.1, server: shop.example.com, request: \"GET / HTTP/1.1\"", "",
			map[string]any{"client": "192.0.2.1", "server": "shop.example.com", "cid": 1}},
		{"nginx with trace", "nginx-error", nginx + "FastCGI sent in stderr: \"PHP message: PHP Fatal error:  Zażółć\n" + phpTrace + "\" while reading, client: 192.0.2.1, server: shop.example.com",
			"FastCGI sent in stderr: \"PHP message: PHP Fatal error:  Zażółć", phpTrace + "\" while reading, client: 192.0.2.1, server: shop.example.com",
			map[string]any{"client": "192.0.2.1", "server": "shop.example.com", "stack_frame_count": 2}},
		{"nginx error log as nginx", "nginx", nginx + "a\nb", "a", "b", nil},
		{"apache trace in codes", "apache-error", apache + `[client 192.0.2.1:55600] PHP Fatal error:  Za\xc5\xbc\xc3\xb3\xc5\x82\xc4\x87 \"x\"\n` + strings.ReplaceAll(strings.ReplaceAll(phpTrace, `\`, `\\`), "\n", `\n`),
			`PHP Fatal error:  Zażółć "x"`, phpTrace,
			map[string]any{"client_ip": "192.0.2.1", "client_port": 55600, "tid": 19, "module": "php", "stack_frame_count": 2}},
		{"apache real line breaks", "apache-error", apache + "boom\n" + phpTrace, "boom", phpTrace, nil},
		{"apache without thread", "apache-error", "[Tue Dec 22 20:50:04.271265 2026] [php:error] [pid 18] [client 192.0.2.1:5] boom", "boom", "",
			map[string]any{"pid": 18, "tid": nil, "client_ip": "192.0.2.1"}},
		{"apache with reason", "apache-error", "[Tue Dec 22 20:50:04 2026] [core:error] [pid 18:tid 19] (13)Permission denied: [client 192.0.2.1:5] AH00035: access denied",
			"(13)Permission denied: AH00035: access denied", "", map[string]any{"client_ip": "192.0.2.1"}},
		{"apache with source file", "apache-error", "[Tue Dec 22 20:50:04 2026] [authz_core:error] [pid 18:tid 19] mod_authz_core.c(815): [client 192.0.2.1:5] AH01626: granted",
			"mod_authz_core.c(815): AH01626: granted", "", map[string]any{"client_ip": "192.0.2.1"}},
		{"apache with resolver error", "apache-error", "[Tue Dec 22 20:50:04 2026] [proxy:error] [pid 18:tid 19] (EAI 2)Name or service not known: more: [client 192.0.2.1:5] AH00898: x",
			"(EAI 2)Name or service not known: more: AH00898: x", "", map[string]any{"client_ip": "192.0.2.1"}},
		{"apache reason without client", "apache-error", "[Tue Dec 22 20:50:04 2026] [proxy:error] [pid 18:tid 19] (111)Connection refused: AH00957: x",
			"(111)Connection refused: AH00957: x", "", map[string]any{"client_ip": nil}},
		{"apache 2.2", "apache-error", "[Tue Dec 22 20:50:04 2026] [error] [client 2001:db8::1] boom", "boom", "", map[string]any{"client_ip": "2001:db8::1", "client_port": nil}},
		{"apache control code stays", "apache-error", apache + `a\x1b[31mb`, `a\x1b[31mb`, "", nil},
		{"apache error log as apache", "apache", apache + "boom", "boom", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := parseEntry(t, mustNew(t, tt.typ, warsaw), tt.text)
			if want := time.Date(2026, 12, 22, 19, 50, 4, 0, time.UTC); !entry.Timestamp.Truncate(time.Second).Equal(want) {
				t.Errorf("time = %s, want %s", entry.Timestamp, want)
			}
			if entry.Level != models.LevelError {
				t.Errorf("level = %s", entry.Level)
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

func TestStartsEntryDependsOnOpenEntry(t *testing.T) {
	const access = `192.0.2.1 - - [22/Dec/2026:20:50:04 +0100] "GET /a HTTP/1.1" 200 5`
	const nginxError = "2026/12/22 20:50:04 [error] 24#24: *1 boom"
	const json = `{"status":500}`
	tests := []struct {
		name, types, first, line string
		starts                   bool
	}{
		{"after an access entry", "nginx apache auto", access, json, true},
		{"after a line nobody knows", "nginx apache auto", json, json, true},
		{"after an error entry", "nginx auto", nginxError, "#0 {main}", false},
		{"access entry with an unknown end", "nginx auto", nginxError, access + ` 0.3 "-" "curl"`, true},
		{"after an access line nobody reads", "nginx auto", access + ` 0.3 "-" "curl"`, json, true},
		{"nothing open", "nginx auto", "", json, false},
		{"message without PHP in front", "wordpress auto", "[22-Dec-2026 10:00:00 UTC] PHP Warning:  x", "[22-Dec-2026 10:00:05 UTC] Payment failed", true},
		{"trace of a line no parser reads", "auto", "[22-Dec-2026 10:00:05 UTC] Payment failed", "#0 {main}", false},
	}
	for _, tt := range tests {
		for _, typ := range strings.Fields(tt.types) {
			if got := StartsEntry(mustNew(t, typ, nil).(MultiLineParser), tt.first, tt.line); got != tt.starts {
				t.Errorf("%s, %s: starts = %v", typ, tt.name, got)
			}
			if tt.first == "" {
				continue
			}
			if got := StartsAfter(mustNew(t, typ, nil).(MultiLineParser), tt.first)(tt.line); got != tt.starts {
				t.Errorf("%s, %s: StartsAfter = %v", typ, tt.name, got)
			}
		}
	}
}

func TestApacheErrorKeepsCodedAndRealTraceLines(t *testing.T) {
	entry, err := mustNew(t, "apache-error", nil).(MultiLineParser).ParseMultiLine([]string{
		`[Tue Dec 22 20:50:04.123456 2026] [php:error] [pid 8] [client 192.0.2.1:5] PHP Fatal error:  boom\nStack trace:\n#0 {main}`, "  thrown"})
	if err != nil {
		t.Fatal(err)
	}
	if got := entry.GetFieldString("stack_trace"); got != "Stack trace:\n#0 {main}\n  thrown" {
		t.Errorf("stack_trace = %q", got)
	}
}

func TestAutoStartPatternOfCustomParserLeavesOtherTracesWhole(t *testing.T) {
	custom, err := NewCustomParser(&CustomParserConfig{Name: "app", Pattern: "^APP (?P<message>.*)$", StartPattern: `^\S`, MessageField: "message"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &autoParser{parsers: []Parser{NewMagentoParser(nil), custom}}
	if StartsEntry(p, "[2026-12-22T10:00:00.1+00:00] main.CRITICAL: boom", "#0 {main}") {
		t.Error("a line of a Magento trace starts an entry")
	}
	if !StartsEntry(p, "[2026-12-22T10:00:00.1+00:00] main.CRITICAL: boom", "APP x") {
		t.Error("an entry of the custom format does not start")
	}
}

func TestCustomParsersKeepTheirOrderAndNames(t *testing.T) {
	registry := NewRegistry()
	config := func(name string) CustomParserConfig {
		return CustomParserConfig{Name: name, Pattern: "^(?P<message>.*)$", MessageField: "message"}
	}
	if err := RegisterCustomParsers(registry, []CustomParserConfig{config("z"), config("a"), config("m")}); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		names := ""
		for _, p := range registry.All() {
			names += p.Name()
		}
		if first, _ := registry.AutoDetect("x"); names != "zam" || first.Name() != "z" {
			t.Fatalf("order %s, first %s", names, first.Name())
		}
	}
	if err := RegisterCustomParsers(registry, []CustomParserConfig{config("auto")}); err == nil {
		t.Error("the name auto is taken by detection")
	}
}

func TestTraceLineStartsNoWebEntry(t *testing.T) {
	for _, name := range []string{"nginx", "nginx-error", "apache", "apache-error"} {
		p := mustNew(t, name, nil).(MultiLineParser)
		for _, line := range []string{"", "Stack trace:", "#0 /www/a.php(8): deep('x')", "  thrown in /www/a.php on line 4", "[previous exception] x"} {
			if p.IsStartOfEntry(line) {
				t.Errorf("%s: %q starts an entry", name, line)
			}
		}
	}
}

func TestNewKnowsEveryRegisteredName(t *testing.T) {
	for _, p := range DefaultRegistry.All() {
		if p.Type() == models.LogTypeCustom {
			continue
		}
		if got := mustNew(t, p.Name(), nil); got.Type() != p.Type() {
			t.Errorf("%s has type %s, want %s", p.Name(), got.Type(), p.Type())
		}
	}
	if _, ok := New("nginx-eror", nil); ok {
		t.Error("an unknown name gives a parser")
	}
}

func TestCustomParserUsesLocation(t *testing.T) {
	p, err := NewCustomParser(&CustomParserConfig{
		Name: "local-time", Pattern: `^(?P<timestamp>\S+ \S+) (?P<message>.*)$`,
		TimestampFormat: "2006-01-02 15:04:05", MessageField: "message",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry := parseEntry(t, p.withOptions(&Options{Location: warsaw}), "2026-07-22 21:50:04 x")
	if want := time.Date(2026, 7, 22, 19, 50, 4, 0, time.UTC); !entry.Timestamp.Equal(want) {
		t.Errorf("time = %s, want %s", entry.Timestamp, want)
	}
}

func TestAutoPicksParserPerEntry(t *testing.T) {
	p := mustNew(t, "auto", warsaw)
	tests := []struct {
		text string
		typ  models.LogType
	}{
		{"[2026-12-22T19:50:04.1+00:00] main.CRITICAL: boom [] []", models.LogTypeMagento},
		{"[22-Dec-2026 19:50:04 UTC] PHP Fatal error:  boom\nStack trace:\n#0 {main}", models.LogTypeWordPress},
		{"2026/12/22 20:50:04 [error] 24#24: *1 boom\n#0 {main}", models.LogTypeNginx},
		{"[Tue Dec 22 20:50:04 2026] [php:error] [pid 18] boom", models.LogTypeApache},
	}
	for _, tt := range tests {
		entry := parseEntry(t, p, tt.text)
		if entry.Type != tt.typ || !entry.Timestamp.Truncate(time.Second).Equal(time.Date(2026, 12, 22, 19, 50, 4, 0, time.UTC)) {
			t.Errorf("%q: got %s at %s", tt.text, entry.Type, entry.Timestamp)
		}
	}
	if _, err := p.Parse("something else"); err == nil {
		t.Error("an unknown line is understood")
	}
}
