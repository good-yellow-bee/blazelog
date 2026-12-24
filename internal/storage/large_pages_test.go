package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHoldPage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	var releases []func()
	for range maxLargePages {
		release, err := HoldPage(ctx, 1000)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	if _, err := HoldPage(ctx, 1000); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one large page too many: err = %v", err)
	}
	if _, err := HoldPage(ctx, largePage); err != nil {
		t.Errorf("small page: %v", err)
	}
	releases[0]()
	releases[0]()
	release, err := HoldPage(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	release()
	releases[1]()
	if len(largePages) != 0 {
		t.Errorf("%d pages still held", len(largePages))
	}
}
