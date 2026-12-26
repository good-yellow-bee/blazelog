package batch

import (
	"errors"
	"testing"
	"time"
)

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("disk is full") }

func TestExportReportsFailedWrite(t *testing.T) {
	for _, format := range []ExportFormat{ExportCSV, ExportJSON} {
		if err := NewExporter(format, fullDisk{}).ExportReport(&Report{Summary: &Summary{}}); err == nil {
			t.Errorf("%s: no error", format)
		}
	}
}

func TestEndOfDayWhenTheClockChanges(t *testing.T) {
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	for _, c := range []struct{ zone, day, next string }{
		{"Europe/Warsaw", "2026-03-29", "2026-03-30"},
		{"Europe/Warsaw", "2026-10-25", "2026-10-26"},
		{"America/Santiago", "2026-09-05", "2026-09-06"}, // the midnight after it is skipped
		{"America/Santiago", "2026-09-06", "2026-09-07"}, // its own midnight is skipped
		{"Asia/Amman", "2021-10-28", "2021-10-29"},       // the midnight after it is repeated
		{"America/Santiago", "2026-04-04", "2026-04-05"}, // the hour before midnight is repeated
	} {
		zone, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Skip(err)
		}
		time.Local = zone
		end, err := ParseDateFlagEndOfDay(c.day)
		if err != nil {
			t.Fatal(err)
		}
		if got, after := end.Format("2006-01-02"), end.Add(time.Nanosecond).Format("2006-01-02"); got != c.day || after != c.next {
			t.Errorf("%s %s ends at %s", c.zone, c.day, end)
		}
	}
}
