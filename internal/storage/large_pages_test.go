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
	var holds []*PageHold
	for range maxLargePages {
		hold, err := HoldPage(ctx, 1000)
		if err != nil {
			t.Fatal(err)
		}
		holds = append(holds, hold)
	}
	if _, err := HoldPage(ctx, 1000); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one large page too many: err = %v", err)
	}
	if _, err := HoldPage(ctx, largePage); err != nil {
		t.Errorf("small page: %v", err)
	}
	holds[0].Writing()
	holds[0].Release()
	holds[0].Release()
	hold, err := HoldPage(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	hold.Release()
	holds[1].Release()
	if len(largePages) != 0 {
		t.Errorf("%d pages still held", len(largePages))
	}
}
