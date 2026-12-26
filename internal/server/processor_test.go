package server

import (
	"strings"
	"testing"
	"unsafe"
)

func TestTruncateString_ClonesBackingStorage(t *testing.T) {
	src := strings.Repeat("a", maxSourceLen+4096)
	got := truncateString(src, maxSourceLen)
	if len(got) != maxSourceLen {
		t.Fatalf("len(got) = %d, want %d", len(got), maxSourceLen)
	}
	if unsafe.StringData(got) == unsafe.StringData(src) {
		t.Fatal("truncateString returned a substring sharing the oversized backing array")
	}
}
