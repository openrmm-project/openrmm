package models

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestJobTimeoutValidation(t *testing.T) {
	for _, valid := range []int{MinJobTimeoutSec, 30, DefaultJobTimeoutSec, 3600, MaxJobTimeoutSec} {
		if err := ValidateJobTimeout(valid); err != nil {
			t.Errorf("ValidateJobTimeout(%d) unexpected error: %v", valid, err)
		}
		got, err := NormalizeJobTimeout(valid)
		if err != nil || got != valid {
			t.Errorf("NormalizeJobTimeout(%d) = (%d, %v), want (%d, nil)", valid, got, err, valid)
		}
		v := valid
		gotPtr, err := NormalizeJobTimeoutPtr(&v)
		if err != nil || gotPtr != valid {
			t.Errorf("NormalizeJobTimeoutPtr(&%d) = (%d, %v), want (%d, nil)", valid, gotPtr, err, valid)
		}
	}

	// Omitted values default to DefaultJobTimeoutSec (600s).
	if got, err := NormalizeJobTimeout(0); err != nil || got != DefaultJobTimeoutSec {
		t.Errorf("NormalizeJobTimeout(0) = (%d, %v), want (%d, nil)", got, err, DefaultJobTimeoutSec)
	}
	if got, err := NormalizeJobTimeoutPtr(nil); err != nil || got != DefaultJobTimeoutSec {
		t.Errorf("NormalizeJobTimeoutPtr(nil) = (%d, %v), want (%d, nil)", got, err, DefaultJobTimeoutSec)
	}

	// Explicit 0 and out-of-range values are rejected.
	for _, bad := range []int{-60, -1, 0, 1, 4, MaxJobTimeoutSec + 1, 1_000_000} {
		if err := ValidateJobTimeout(bad); err == nil {
			t.Errorf("ValidateJobTimeout(%d) expected error, got nil", bad)
		}
		v := bad
		if _, err := NormalizeJobTimeoutPtr(&v); err == nil {
			t.Errorf("NormalizeJobTimeoutPtr(&%d) expected error, got nil", bad)
		}
		if bad != 0 {
			if _, err := NormalizeJobTimeout(bad); err == nil {
				t.Errorf("NormalizeJobTimeout(%d) expected error, got nil", bad)
			}
		}
	}
}

func TestValidateScheduleTimeout(t *testing.T) {
	base := Task{ScheduleKind: ScheduleInterval, IntervalSec: 3600, Timezone: "UTC"}

	tDefault := base
	if err := ValidateSchedule(&tDefault); err != nil {
		t.Fatalf("default timeout: %v", err)
	}
	if tDefault.TimeoutSec != DefaultJobTimeoutSec {
		t.Fatalf("default TimeoutSec = %d, want %d", tDefault.TimeoutSec, DefaultJobTimeoutSec)
	}

	tCustom := base
	tCustom.TimeoutSec = 7200
	if err := ValidateSchedule(&tCustom); err != nil {
		t.Fatalf("custom timeout: %v", err)
	}
	if tCustom.TimeoutSec != 7200 {
		t.Fatalf("custom TimeoutSec = %d, want 7200", tCustom.TimeoutSec)
	}

	for _, bad := range []int{-1, 4, 86401} {
		tk := base
		tk.TimeoutSec = bad
		if err := ValidateSchedule(&tk); err == nil || !strings.Contains(err.Error(), "timeout_sec") {
			t.Errorf("ValidateSchedule(TimeoutSec=%d) err = %v, want timeout_sec error", bad, err)
		}
	}
}

func TestPolicyReviewSealIncludesTaskTimeout(t *testing.T) {
	r1 := PolicyReview{
		Policy: Policy{ID: "p1", Name: "Backups"},
		Tasks:  []Task{{ID: "t1", Name: "Nightly backup", Shell: ShellBash, Script: "backup.sh", ScheduleKind: ScheduleDaily, RunAtMinute: 120, TimeoutSec: 600}},
	}
	r2 := PolicyReview{
		Policy: Policy{ID: "p1", Name: "Backups"},
		Tasks:  []Task{{ID: "t1", Name: "Nightly backup", Shell: ShellBash, Script: "backup.sh", ScheduleKind: ScheduleDaily, RunAtMinute: 120, TimeoutSec: 7200}},
	}
	r1.Seal()
	r2.Seal()
	if r1.Fingerprint == "" || r2.Fingerprint == "" {
		t.Fatal("expected non-empty fingerprints")
	}
	if r1.Fingerprint == r2.Fingerprint {
		t.Fatalf("changing Task.TimeoutSec must change PolicyReview fingerprint (both %s)", r1.Fingerprint)
	}
}

func TestEditTaskAllowsTimeoutSec(t *testing.T) {
	changes := &EditChanges{Fields: map[string]json.RawMessage{"timeout_sec": json.RawMessage(`3600`)}}
	if err := ValidateEditChanges(EditTask, changes); err != nil {
		t.Fatalf("ValidateEditChanges(EditTask, timeout_sec) failed: %v", err)
	}
}
