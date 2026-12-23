package ledger

import (
	"regexp"
	"strings"
	"testing"
)

func TestSameShown(t *testing.T) {
	php := regexp.MustCompile(`^\[[^\]]+\] (?:PHP [A-Z][a-z ]+: +)?`)
	woo := regexp.MustCompile(`^\S+ [A-Z]+ `)
	web := regexp.MustCompile(`^\S+ - - \[[^\]]+\] `)
	const (
		webLine  = `192.0.2.1 - - [23/Dec/2026:10:00:00 +0100] "GET /a?x=1&y=2 HTTP/1.1" 500 12 "-" "UA"`
		phpHead  = "[23-Dec-2026 10:00:00 UTC] PHP Fatal error:  "
		message  = "Uncaught A\\B: BLZ-a-0000001 Zażółć jan@example.com in /srv/a.php:3"
		trace    = "Stack trace:\n#0 {main}\n  thrown in /srv/a.php on line 3"
		wooHead  = "2026-12-23T10:00:00+00:00 CRITICAL "
		wooTail  = ` CONTEXT: {"n":3,"ip":"192.0.2.1","backtrace":["","#0 /srv/a.php(3): f()","#1 {main}"]}`
		wooTrace = "#0 /srv/a.php(3): f()\n#1 {main}"
	)
	masked := strings.Replace(message, "jan@example.com", "[email]", 1)
	context := map[string]any{"n": 3.0, "ip": "[ip]", "backtrace": []any{"", "#0 /srv/a.php(3): f()", "#1 {main}"}}
	long := strings.Repeat("ż", 40000)
	kept := long[:65400]
	cut := func(missing string) string { return kept + " [cut by blazelog: " + missing + " bytes left out]" }

	tests := []struct {
		name    string
		head    *regexp.Regexp
		written string
		row     Row
		want    string // part of the answer, empty when the entry is whole
	}{
		{"whole", php, phpHead + message + "\n" + trace, Row{Message: message, Trace: trace}, ""},
		{"masked", php, phpHead + message + "\n" + trace, Row{Message: masked, Trace: trace}, ""},
		{"placeholder at the end", php, phpHead + "id jan@example.com\n" + trace, Row{Message: "id [email]", Trace: trace}, ""},
		{"two placeholders", php, phpHead + "Jan Nowak jan@example.com x", Row{Message: "[name] [email] x"}, ""},
		{"path masked", php, phpHead + message, Row{Message: strings.Replace(masked, "/srv/a.php", "[address]", 1)}, `masked "/srv/a.php" as [address]`},
		{"class changed", php, phpHead + message, Row{Message: strings.Replace(message, `A\B`, "A", 1)}, "message differs"},
		{"trace missing", php, phpHead + message + "\n" + trace, Row{Message: message}, "left out"},
		{"trace cut", php, phpHead + message + "\n" + trace, Row{Message: message, Trace: "Stack trace:\n#0 {main}"}, "left out"},
		{"foreign trace", php, phpHead + message + "\n" + trace, Row{Message: message, Trace: trace + "\nx"}, "trace differs"},
		{"level kept in message", php, phpHead + message, Row{Message: "PHP Fatal error:  " + message}, "message differs"},
		{"context", woo, wooHead + message + wooTail, Row{Message: masked, Trace: wooTrace, Fields: map[string]any{"context": context}}, ""},
		{"order number", woo, wooHead + message + ` CONTEXT: {"order_id":12}`, Row{Message: masked, Fields: map[string]any{"context": map[string]any{"order_id": "[order]"}}}, ""},
		{"long order number", woo, wooHead + message + ` CONTEXT: {"order_id":1234567}`, Row{Message: masked, Fields: map[string]any{"context": map[string]any{"order_id": "[order]"}}}, ""},
		{"context missing", woo, wooHead + message + wooTail, Row{Message: masked}, "context differs"},
		{"context value", woo, wooHead + message + ` CONTEXT: {"n":4}`, Row{Message: masked, Fields: map[string]any{"context": map[string]any{"n": 3.0}}}, "context.n is"},
		{"cut with its mark", php, phpHead + long, Row{Message: cut("14600")}, ""},
		{"cut with a wrong mark", php, phpHead + long, Row{Message: cut("5")}, "the mark says"},
		{"cut without a mark", php, phpHead + long, Row{Message: kept}, "left out"},
		{"short text cut", php, phpHead + "abc def", Row{Message: "abc [cut by blazelog: 4 bytes left out]"}, "although it is short"},
		{"request", web, webLine, Row{Message: "GET /a?x=[query]&y=[query] 500"}, ""},
		{"request cut", web, webLine, Row{Message: "GET /a?x=[query] 500"}, "message differs"},
		{"line number masked", php, phpHead + message, Row{Message: strings.Replace(masked, "php:3", "php:[order]", 1)}, `masked "3" as [order]`},
		{"order in words", php, phpHead + "Order nr 123, zamówieniu 456 failed", Row{Message: "Order nr [order], zamówieniu [order] failed"}, ""},
		{"path as query", php, phpHead + "x in /srv/a.php:3", Row{Message: "x in [query]:3"}, `masked "/srv/a.php" as [query]`},
		{"class as query", php, phpHead + "Uncaught A: x", Row{Message: "Uncaught [query]: x"}, `masked "A" as [query]`},
		{"anonymous class as email", php, phpHead + "Call to A@anonymous::pay()", Row{Message: "Call to [email]()"}, "as [email]"},
		{"method as address", php, phpHead + "A_B::save() failed", Row{Message: "A_B[ip]save() failed"}, `masked "::" as [ip]`},
		{"class and method as address", php, phpHead + "Cafe::add() failed", Row{Message: "[ip]() failed"}, `masked "Cafe::add" as [ip]`},
		{"address", php, phpHead + "from 192.0.2.1:80 failed", Row{Message: "from [ip] failed"}, ""},
		{"cut to almost nothing", php, phpHead + strings.Repeat("a", 70000), Row{Message: "aaa [cut by blazelog: 69997 bytes left out]"}, "much shorter"},
		{"trace behind a cut message", php, phpHead + long, Row{Message: cut("14600"), Trace: "#0 x"}, "a trace behind"},
		{"backtrace missing", woo, wooHead + message + wooTail, Row{Message: masked, Fields: map[string]any{"context": context}}, "trace is missing"},
		{"foreign context", woo, wooHead + message, Row{Message: masked, Fields: map[string]any{"context": map[string]any{"n": 3.0}}}, "not in the log"},
		{"number as text", woo, wooHead + message + ` CONTEXT: {"n":3}`, Row{Message: masked, Fields: map[string]any{"context": map[string]any{"n": "3"}}}, "context.n is"},
		{"bad letters", php, phpHead + "Za\xbf\xf3 x", Row{Message: "Za\uFFFD x"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SameShown(tt.written, tt.head, &tt.row, PersonalData("Jan Nowak"))
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSameShownApache(t *testing.T) {
	head := regexp.MustCompile(`^\[[^\]]+\] `)
	row := Row{Type: "apache", Message: "PHP Fatal error:  Zażółć", Trace: "Stack trace:\n#0 {main}"}
	written := `[Wed Dec 23 10:00:00 2026] PHP Fatal error:  Za\xc5\xbc\xc3\xb3\xc5\x82\xc4\x87\nStack trace:\n#0 {main}`
	if got := SameShown(written, head, &row, PersonalData()); got != "" {
		t.Error(got)
	}
}

func TestSameShownPrestaShop(t *testing.T) {
	excHead := regexp.MustCompile(`^\*[A-Z]+\* \s*(?:v\S+\s+)?(?P<time>\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2}): `)
	excRow := Row{Type: "prestashop", Message: "Błąd: Zażółć gęślą jaźń at line 2 in file /srv/a.php"}
	excWritten := "*ERROR* \tv9.2.2\t2026/12/23 - 10:00:00: Błąd: Zaż&oacute;łć gęślą jaźń at line 2 in file /srv/a.php"
	if got := SameShown(excWritten, excHead, &excRow, PersonalData()); got != "" {
		t.Errorf("exception file: %s", got)
	}

	prodHead := regexp.MustCompile(`^\[[^\]]+\] [\w.-]+\.[A-Z]+: `)
	prodRow := Row{Type: "prestashop", Message: "BLZ-a-0000001 step"}
	prodWritten := `[2026-12-23T10:00:00.123456+01:00] app.INFO: BLZ-a-0000001 step [] []`
	if got := SameShown(prodWritten, prodHead, &prodRow, PersonalData()); got != "" {
		t.Errorf("monolog empty context: %s", got)
	}

	ctxRow := Row{
		Type:    "prestashop",
		Message: "Error thrown",
		Trace:   "[stacktrace]\n#0 /srv/a.php(1): f()",
		Fields:  map[string]any{"context": map[string]any{"exception": "[object] (RuntimeException(code: 0): fail at /srv/a.php:1)\n[stacktrace]\n#0 /srv/a.php(1): f()"}},
	}
	ctxWritten := "[2026-12-23T10:00:00.123456+01:00] console.CRITICAL: Error thrown {\"exception\":\"[object] (RuntimeException(code: 0): fail at /srv/a.php:1)\n[stacktrace]\n#0 /srv/a.php(1): f()\"} []"
	if got := SameShown(ctxWritten, prodHead, &ctxRow, PersonalData()); got != "" {
		t.Errorf("monolog exception context: %s", got)
	}

	missingTrace := ctxRow
	missingTrace.Trace = ""
	if got := SameShown(ctxWritten, prodHead, &missingTrace, PersonalData()); !strings.Contains(got, "trace is missing") {
		t.Errorf("missing monolog trace: got %q, want trace is missing", got)
	}

	partialTrace := ctxRow
	partialTrace.Trace = "[stacktrace]"
	if got := SameShown(ctxWritten, prodHead, &partialTrace, PersonalData()); !strings.Contains(got, "trace differs") {
		t.Errorf("truncated monolog trace: got %q, want trace differs", got)
	}

	droppedNumber := Row{Type: "prestashop", Message: "failed with code"}
	if got := SameShown(`[2026-12-23T10:00:00.123456+01:00] app.ERROR: failed with code 500`, prodHead, &droppedNumber, PersonalData()); !strings.Contains(got, "left out") {
		t.Errorf("dropped trailing number: got %q, want left out", got)
	}
}

func TestCompareUsesSame(t *testing.T) {
	id := ID("a", 1)
	rows := []Row{{Message: id}}
	res := Compare([]Caused{{ID: id}}, map[string]Written{id: {Count: 1, Text: id}}, rows, Options{
		Same: func(got, written string, row *Row) bool { return got != id || written != id || row.Message != id },
	})
	if res.Damaged != 1 {
		t.Errorf("the answer of Same was not used: %+v", res)
	}
}
