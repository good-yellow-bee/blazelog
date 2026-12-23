package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"
)

func TestCountFile(t *testing.T) {
	start := regexp.MustCompile(`^\[`)
	for _, tt := range []struct {
		text  string
		start *regexp.Regexp
		want  int
	}{
		{"", start, 0},
		{"[1] a\n#0 x\n\n#1 y\n[2] b", start, 2},
		{"raw\nraw\n[1] a\ntrace\n", start, 3},
		{"GET 1\nGET 2\n", nil, 2},
	} {
		path := filepath.Join(t.TempDir(), "x.log")
		if err := os.WriteFile(path, []byte(tt.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := countFile(path, tt.start); err != nil || got != tt.want {
			t.Errorf("%q: got %d, %v, want %d", tt.text, got, err, tt.want)
		}
	}
}

func TestMerge(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC) }
	got := merge([]window{{at(5), at(7)}, {at(1), at(3)}, {at(2), at(4)}, {at(6), at(6)}})
	if want := []window{{at(1), at(4)}, {at(5), at(7)}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
