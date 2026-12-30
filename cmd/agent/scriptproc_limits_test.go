package main

import "testing"

func TestScriptLimitsCPUPercentOverride(t *testing.T) {
	env := func(value string) func(string) string {
		return func(key string) string {
			if key == envScriptMaxCPUPct {
				return value
			}
			return ""
		}
	}
	cases := []struct {
		name  string
		value string
		want  int
	}{
		{"unset keeps no cap", "", 0},
		{"a cap", "150", 150},
		{"zero is no cap", "0", 0},
		{"spaces are trimmed", " 50 ", 50},
		{"not a number is ignored", "half", 0},
		{"negative is ignored", "-5", 0},
		{"beyond the bound is ignored", "999999", 0},
		{"the bound itself", "102400", 102400},
	}
	for _, tc := range cases {
		got := scriptLimitsWith(scriptLimits{}, env(tc.value)).MaxCPUPercent
		if got != tc.want {
			t.Errorf("%s: MaxCPUPercent=%d, want %d", tc.name, got, tc.want)
		}
	}
	// An operator's cap leaves the other limits as they were.
	got := scriptLimitsWith(scriptLimits{MaxProcesses: 7, MaxMemoryBytes: 9}, env("25"))
	if got.MaxProcesses != 7 || got.MaxMemoryBytes != 9 || got.MaxCPUPercent != 25 {
		t.Errorf("limits = %+v", got)
	}
}
