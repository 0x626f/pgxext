package timescaledb

import (
	"testing"
	"time"
)

func TestRetentionAndColumnstoreSemanticDefaults(t *testing.T) {
	retention := NewRetentionPolicy(FixedInterval(30 * 24 * time.Hour))
	zeroSchedule := RetentionPolicy{DropAfter: retention.DropAfter}
	if !RetentionPoliciesEqual(retention, zeroSchedule) {
		t.Fatal("retention default schedule should be semantic")
	}
	columnstore := NewColumnstorePolicy(FixedInterval(7 * 24 * time.Hour))
	zeroColumnstore := ColumnstorePolicy{After: columnstore.After}
	if !ColumnstorePoliciesEqual(columnstore, zeroColumnstore) {
		t.Fatal("columnstore default schedule should be semantic")
	}
	if decision, err := DecideRetentionPolicy(&retention, zeroSchedule, true); err != nil || decision != PolicyDecisionNoop {
		t.Fatalf("retention noop decision = %q, %v", decision, err)
	}
	retentionDrift := retention
	retentionDrift.DropAfter = FixedInterval(31 * 24 * time.Hour)
	if decision, err := DecideRetentionPolicy(&retentionDrift, retention, true); err != nil || decision != PolicyDecisionReplace {
		t.Fatalf("retention replace decision = %q, %v", decision, err)
	}
	if decision, err := DecideColumnstorePolicy(&columnstore, zeroColumnstore, true); err != nil || decision != PolicyDecisionNoop {
		t.Fatalf("columnstore noop decision = %q, %v", decision, err)
	}
	columnstoreDrift := columnstore
	columnstoreDrift.After = FixedInterval(8 * 24 * time.Hour)
	if decision, err := DecideColumnstorePolicy(&columnstoreDrift, columnstore, true); err != nil || decision != PolicyDecisionReplace {
		t.Fatalf("columnstore replace decision = %q, %v", decision, err)
	}
}
