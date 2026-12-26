package parser

import "testing"

type countingParser struct {
	Parser
	asked int
}

func (p *countingParser) CanParse(line string) bool {
	if line == "first" {
		p.asked++
	}
	return line == "first"
}

func TestStartsAfterLooksAtTheFirstLineOnce(t *testing.T) {
	member := &countingParser{}
	starts := StartsAfter(&autoParser{parsers: []Parser{member}}, "first")
	for range 10 {
		if starts("more") {
			t.Fatal("a continuation began an entry")
		}
	}
	if member.asked != 1 {
		t.Errorf("asked about the first line %d times, want 1", member.asked)
	}
}
