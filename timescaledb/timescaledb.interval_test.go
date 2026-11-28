package timescaledb

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestIntervalRendering(t *testing.T) {
	fixed := FixedInterval(15 * time.Second)
	if got, err := fixed.SQL(); err != nil || got != "INTERVAL '15000000 microseconds'" {
		t.Fatalf("fixed SQL = %q, %v", got, err)
	}
	calendar := CalendarMonths(3)
	if got, err := calendar.SQL(); err != nil || got != "INTERVAL '3 months'" {
		t.Fatalf("calendar SQL = %q, %v", got, err)
	}
	value, err := fixed.pgValue()
	if err != nil {
		t.Fatalf("pgValue: %v", err)
	}
	interval := value.(pgtype.Interval)
	if interval.Microseconds != 15_000_000 || interval.Months != 0 || !interval.Valid {
		t.Fatalf("unexpected pg interval: %+v", interval)
	}
}

func TestIntervalRejectsUnsupportedWidths(t *testing.T) {
	for _, interval := range []Interval{
		OpenEndedInterval(),
		FixedInterval(0),
		FixedInterval(-time.Second),
		FixedInterval(time.Nanosecond),
		CalendarMonths(0),
		CalendarMonths(-1),
	} {
		if err := interval.Validate(); err == nil {
			t.Fatalf("Validate(%+v) unexpectedly succeeded", interval)
		}
	}
	_, err := intervalFromPG(pgtype.Interval{Months: 1, Days: 1, Valid: true})
	if err == nil || !strings.Contains(err.Error(), "mixed") {
		t.Fatalf("mixed interval error = %v", err)
	}
	for _, value := range []pgtype.Interval{
		{Days: 1, Microseconds: math.MaxInt64, Valid: true},
		{Days: -1, Microseconds: math.MinInt64, Valid: true},
	} {
		if _, err := intervalFromPG(value); err == nil || !strings.Contains(err.Error(), "overflows") {
			t.Fatalf("overflow interval error = %v", err)
		}
	}
}
