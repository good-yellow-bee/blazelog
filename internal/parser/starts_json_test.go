package parser

import "testing"

func TestMonologJSONStartsAnEntryInAnyKeyOrder(t *testing.T) {
	p := mustNew(t, "magento", nil).(MultiLineParser)
	for line, want := range map[string]bool{
		`{"datetime":"2026-12-22T10:00:00+00:00","level_name":"ERROR","message":"boom"}`: true,
		`{"level_name":"ERROR","context":{},"datetime":"2026-12-22T10:00:00+00:00"}`:     true,
		`{"context":{"level_name":"ERROR","datetime":"2026-12-22T10:00:00+00:00"}}`:      false,
		`{"level_name":"ERROR","message":"no time"}`:                                     false,
		`{"level_name":"ERROR","datetime":"2026-12-22T10:00:00+00:00"`:                   false,
	} {
		if got := p.IsStartOfEntry(line); got != want {
			t.Errorf("%s: starts = %v, want %v", line, got, want)
		}
	}
}

func TestAutoReadsMonologJSONInAnyKeyOrder(t *testing.T) {
	line := `{"datetime":"2026-12-22T10:00:00+00:00","level_name":"ERROR","channel":"main","message":"boom"}`
	entry, err := mustNew(t, "auto", nil).Parse(line)
	if err != nil || entry.Message != "boom" {
		t.Fatalf("entry %+v, error %v", entry, err)
	}
}

func TestPHPMessageOfTheSameWorkerWithoutLevelStartsAnEntry(t *testing.T) {
	p := mustNew(t, "php", nil).(MultiLineParser)
	wrapped := func(text string) string {
		return `[22-Dec-2026 10:00:00] WARNING: [pool www] child 7 said into stderr: "` + text + `"`
	}
	first := wrapped("NOTICE: PHP message: PHP Warning:  first")
	if !StartsEntry(p, first, wrapped("PHP message: PHP Fatal error:  second")) {
		t.Error("the second message joined the first")
	}
	if !StartsEntry(p, first, wrapped("PHP message: PHP Error:  third")) {
		t.Error("an error joined the first message")
	}
	for _, more := range []string{"and more of the first", "PHP Stack trace:", "PHP   1. {main}() /var/www/a.php:0"} {
		if StartsEntry(p, first, wrapped("PHP message: "+more)) {
			t.Errorf("%q began an entry", more)
		}
	}
}
