package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/tailer"
)

// A long first line, then a long trace.
func BenchmarkJoinAuto(b *testing.B) {
	first := "[2026-12-22T10:00:00+00:00] main.ERROR: " + strings.Repeat("x ", 30000)
	for _, lines := range []int{1000, 2000} {
		b.Run(fmt.Sprint(lines), func(b *testing.B) {
			p, ok := parser.New("auto", parser.DefaultParserOptions())
			if !ok {
				b.Fatal("no auto parser")
			}
			for b.Loop() {
				j := newJoiner(p, nil)
				j.add(&tailer.Line{Text: first})
				for range lines {
					j.add(&tailer.Line{Text: "#0 /app/a.php(1): save()"})
				}
			}
		})
	}
}
