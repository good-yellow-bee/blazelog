package jsonlist

import (
	"bytes"
	"encoding/json"
	"testing"
)

type largestWrite struct {
	bytes.Buffer
	largest int
}

func (w *largestWrite) Write(p []byte) (int, error) {
	w.largest = max(w.largest, len(p))
	return w.Buffer.Write(p)
}

func TestWrite(t *testing.T) {
	for _, items := range [][]map[string]string{{}, {{"a": "<&>"}}, {{"b": "1", "a": "2"}, {"c": "3"}}} {
		var want bytes.Buffer
		if err := json.NewEncoder(&want).Encode(map[string]any{"items": items}); err != nil {
			t.Fatal(err)
		}
		got := &largestWrite{}
		if err := Write(got, `{"items":`, len(items), func(i int) any { return items[i] }, "}"); err != nil {
			t.Fatal(err)
		}
		if got.String() != want.String() {
			t.Errorf("got %q, want %q", got.String(), want.String())
		}
		if len(items) > 1 && got.largest >= got.Len()/2 {
			t.Errorf("a write of %d of %d bytes: the list was built at once", got.largest, got.Len())
		}
	}
}
