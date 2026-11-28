package devhealthfacts

import (
	"reflect"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

func TestFlowWindowDaysFarPastStartIsCalendarDays(t *testing.T) {
	start := time.Date(1500, 1, 1, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b := factTimeBound{active: true, hasStart: true, start: start, end: end, endExclusive: true}
	fields := map[string]contextfabric.FactValue{}
	addFlowWindowFields(fields, b, flowWindowTotals{})
	want := calendarWant(start, end)
	if got := fields["window_days"]; !reflect.DeepEqual(got, contextfabric.IntegerFactValue(want)) {
		t.Fatalf("window_days = %v, want %d", got, want)
	}
}

func calendarWant(start, end time.Time) int64 {
	n := int64(0)
	for d := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC); d.Before(end); d = d.AddDate(0, 0, 1) {
		n++
	}
	return n
}
