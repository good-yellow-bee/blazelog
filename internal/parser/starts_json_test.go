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

func TestPHPMessageOfTheSameWorkerWithoutLevelStartsAnEntry(t *testing.T) {
	p := mustNew(t, "php", nil).(MultiLineParser)
	wrapped := func(text string) string {
		return `[22-Dec-2026 10:00:00] WARNING: [pool www] child 7 said into stderr: "` + text + `"`
	}
	first := wrapped("NOTICE: PHP message: PHP Warning:  first")
	if !StartsEntry(p, first, wrapped("PHP message: PHP Fatal error:  second")) {
		t.Error("the second message joined the first")
	}
	if StartsEntry(p, first, wrapped("PHP message: and more of the first")) {
		t.Error("a continuation began an entry")
	}
}
