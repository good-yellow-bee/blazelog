package server

import (
	"testing"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
)

func TestEveryLogTypeHasAName(t *testing.T) {
	seen := map[string]bool{}
	for number, name := range blazelogv1.LogType_name {
		got := typeToString(blazelogv1.LogType(number))
		if (got == "unknown") != (number == 0) || seen[got] {
			t.Errorf("%s is stored as %q", name, got)
		}
		seen[got] = true
	}
}
