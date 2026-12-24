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
	// maxLargePages bounds the server's memory: a page of 1000 large entries takes about 300 MB.
	maxLargePages = 2
	// largePageHold keeps a client that reads slowly from blocking the others.
	largePageHold = 30 * time.Second
)

var largePages = make(chan struct{}, maxLargePages)

// HoldPage waits until a page of up to limit entries may be built. Call release
// once the page is written.
func HoldPage(ctx context.Context, limit int) (release func(), err error) {
	if limit <= largePage {
		return func() {}, nil
	}
	select {
	case largePages <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("wait to build a large page: %w", ctx.Err())
	}
	free := sync.OnceFunc(func() { <-largePages })
	timer := time.AfterFunc(largePageHold, free)
	return func() {
		timer.Stop()
		free()
	}, nil
}
