package main

import (
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

func TestMagentoReportIDIsExpectedToBeMasked(t *testing.T) {
	p, err := loadPlatform("magento")
	if err != nil {
		t.Fatal(err)
	}
	id := "319632f78b8cb2242e84c18306d8f33442c4528cf93daaae5a2662cb5edda6aa"
	got := p.masked(`x {"report_id":"` + id + `","other":"` + id + `"} []`)
	if want := `x {"report_id":"[token]","other":"` + id + `"} []`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	cut := strings.Repeat("a", agent.MaxEntryBytes) + `{"report_id":"` + id + `"}`
	if p.masked(cut) != cut {
		t.Error("a value behind the cut was replaced")
	}
	if _, err := compileMasked([]string{`[0-9a-f]{64}`}); err == nil {
		t.Error("a pattern without a group was accepted")
	}
}

func TestMagentoEntryWithReportID(t *testing.T) {
	p, err := loadPlatform("magento")
	if err != nil {
		t.Fatal(err)
	}
	src := p.Sources["exception"]
	id := "319632f78b8cb2242e84c18306d8f33442c4528cf93daaae5a2662cb5edda6aa"
	text := `[2026-07-01T10:00:00.000000+00:00] main.CRITICAL: broken {"report_id":"` + id + `"} []`
	c := &run{driver: &driver{platform: p}}
	for stored, masked := range map[string]bool{"[token]": true, id: false} {
		row := &ledger.Row{Message: "broken", Extra: []string{"CRITICAL", "main"}, Level: "fatal", Type: "magento",
			Time:   time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC),
			Fields: map[string]any{"channel": "main", "magento_level": "CRITICAL", "context": map[string]any{"report_id": stored}}}
		if got := c.problem(src, "fatal", &request{}, text, row); (got == "") != masked {
			t.Errorf("a row with %s: %q", stored, got)
		}
	}
}
