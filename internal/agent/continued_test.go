package agent

import (
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	"github.com/good-yellow-bee/blazelog/internal/tailer"
)

func TestASecretCutByAPauseStaysHidden(t *testing.T) {
	p, ok := parser.New("nginx", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	for name, test := range map[string]struct {
		parts []string
		want  string
	}{
		"key before the pause":   {[]string{"login password=", "quartz-owl done"}, "[secret] done"},
		"pause inside the value": {[]string{"login password=qua", "rtz-owl done"}, " done"},
		"two pauses":             {[]string{"login pass", "word=", "quartz-owl done"}, "[secret] done"},
		"only the value":         {[]string{"login password=qua", "rtz-owl"}, "[secret]"},
		"nothing crosses":        {[]string{"GET /ind", "ex.php done"}, "ex.php done"},
	} {
		j := newJoiner(p, privacy.Default())
		var last string
		for i, part := range test.parts {
			for _, done := range j.add(&tailer.Line{Text: part, Partial: i < len(test.parts)-1}) {
				last = done.entry.Raw
			}
		}
		if last != test.want || strings.Contains(last, "rtz") {
			t.Errorf("%s: %q, want %q", name, last, test.want)
		}
	}
}

func TestALineAfterACompleteOneIsReadByItself(t *testing.T) {
	p, ok := parser.New("nginx", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	j := newJoiner(p, privacy.Default())
	var last string
	for _, line := range []tailer.Line{{Text: "login password=", Partial: true}, {Text: ""}, {Text: "quartz-owl done"}} {
		for _, done := range j.add(&line) {
			last = done.entry.Raw
		}
	}
	if last != "quartz-owl done" {
		t.Errorf("got %q", last)
	}
}
