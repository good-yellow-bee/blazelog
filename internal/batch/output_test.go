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
	zone, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Skip(err)
	}
	local := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = local })
	for _, day := range []string{"2026-03-29", "2026-10-25"} {
		end, err := ParseDateFlagEndOfDay(day)
		if err != nil || end.Format("2006-01-02 15:04:05.999999999") != day+" 23:59:59.999999999" {
			t.Errorf("%s ends at %s, %v", day, end, err)
		}
	}
}
