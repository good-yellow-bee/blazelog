package ledger

import (
	"fmt"
	"time"
)

// Settle asks for the count again and again until it stayed the same for the quiet time.
// An answer slower than slow means a stalled machine: its silence proves nothing and is not counted.
func Settle(count func() (int, error), step, slow, quiet, limit time.Duration) (stalled time.Duration, err error) {
	last, silent := -1, time.Duration(0)
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); {
		begin := time.Now()
		n, err := count()
		if err != nil {
			return stalled, err
		}
		time.Sleep(step)
		if took := time.Since(begin); took > slow {
			stalled += took
		} else {
			silent += took
		}
		if n != last {
			last, silent = n, 0
		}
		if silent > quiet {
			return stalled, nil
		}
	}
	return stalled, fmt.Errorf("the count did not settle within %s, last %d", limit, last)
}
