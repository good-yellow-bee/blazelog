package ledger

import (
	"errors"
	"testing"
	"time"
)

const never = time.Hour

func TestSettleWaitsForLateRows(t *testing.T) {
	calls := 0
	count := func() (int, error) {
		calls++
		if calls < 10 {
			return 100, nil // looks complete
		}
		return 200, nil
	}
	if _, err := Settle(count, 5*time.Millisecond, never, 200*time.Millisecond, time.Minute); err != nil {
		t.Fatal(err)
	}
	if calls <= 10 {
		t.Errorf("stopped after %d counts, before the last rows were quiet", calls)
	}
}

func TestSettleFailsAtTheLimit(t *testing.T) {
	n := 0
	growing := func() (int, error) { n++; return n, nil }
	if _, err := Settle(growing, time.Millisecond, never, 20*time.Millisecond, 100*time.Millisecond); err == nil {
		t.Error("a count that keeps growing must be an error")
	}
}

func TestSettleDoesNotTrustAStalledMachine(t *testing.T) {
	slow := func() (int, error) { time.Sleep(5 * time.Millisecond); return 1, nil }
	stalled, err := Settle(slow, time.Millisecond, 2*time.Millisecond, 20*time.Millisecond, 100*time.Millisecond)
	if err == nil || stalled < 50*time.Millisecond {
		t.Errorf("slow answers must not count as silence, got %s, %v", stalled, err)
	}
}

func TestSettleReportsACountError(t *testing.T) {
	broken := errors.New("no database")
	if _, err := Settle(func() (int, error) { return 0, broken }, 0, never, 0, time.Minute); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
}
