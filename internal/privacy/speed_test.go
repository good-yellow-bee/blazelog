package privacy

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// Not parallel: it reads the allocations of the whole process.
func TestRepeatedFieldsDoNotCopyTheRestOfTheText(t *testing.T) {
	text := strings.Repeat("city=X,", 36_000)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_ = Default().MaskText(text)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 2500<<20 { // the race detector alone takes half
		t.Errorf("%d bytes of text took %d MiB", len(text), allocated>>20)
	}
}

func TestPostcodesBeforeALongBlankTailTakeLinearTime(t *testing.T) {
	text := strings.Repeat("00-950 x ", 20_000) + strings.Repeat(" ", 400_000)
	start := time.Now()
	_ = Default().MaskText(text)
	if d := time.Since(start); d > 8*time.Second { // under -race with coverage the fixed code takes about 1 s
		t.Errorf("took %v", d)
	}
}

func BenchmarkBrackets(b *testing.B) {
	m := Default()
	for name, text := range map[string]string{
		"personal":  "a=1 city" + strings.Repeat("[city]", 2500),
		"secret":    "a=1 pwd" + strings.Repeat("[pwd]", 3000),
		"mixed":     "a=1 " + strings.Repeat("city[x]", 2100),
		"ordinary":  `[2026-12-22T10:00:00+00:00] main.ERROR: {"city":"x","password":"y","token_count":3} customer_id[1]=2 sessions: 4`,
		"manywords": strings.Repeat("the keys of the city order of passes ", 400),
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				_ = m.MaskText(text)
			}
		})
	}
}
