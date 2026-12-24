package storage

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	// largePage is the number of entries above which a page counts as large.
	largePage = 100
	// maxLargePages limits the server's memory: a page of 1000 large entries takes about 300 MB.
	maxLargePages = 2
	// largePageHold is how long a client that reads slowly can keep others waiting.
	largePageHold = 30 * time.Second
)

var largePages = make(chan struct{}, maxLargePages)

// PageHold is the place of one page being built.
type PageHold struct {
	free  func() // nil for a small page
	timer *time.Timer
}

// HoldPage waits until a page of up to limit entries may be built. Call Writing
// before the page is sent and Release after it.
func HoldPage(ctx context.Context, limit int) (*PageHold, error) {
	if limit <= largePage {
		return &PageHold{}, nil
	}
	select {
	case largePages <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("wait to build a large page: %w", ctx.Err())
	}
	return &PageHold{free: sync.OnceFunc(func() { <-largePages })}, nil
}

// Writing gives up the place after largePageHold, however long the client takes.
func (p *PageHold) Writing() {
	if p.free != nil {
		p.timer = time.AfterFunc(largePageHold, p.free)
	}
}

// Release frees the place. It is safe to call after Writing has freed it.
func (p *PageHold) Release() {
	if p.timer != nil {
		p.timer.Stop()
	}
	if p.free != nil {
		p.free()
	}
}
