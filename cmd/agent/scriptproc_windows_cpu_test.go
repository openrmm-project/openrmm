//go:build windows

package main

import "testing"

func TestJobCPURateIsAShareOfAllProcessors(t *testing.T) {
	cases := []struct{ percent, cpus, want int }{
		{100, 4, 2500},   // one processor of four
		{200, 4, 5000},   // two of four
		{400, 4, 10000},  // all of them
		{1000, 4, 10000}, // more than the machine has: no cap in effect
		{1, 64, 1},       // never below the least the API takes
		{50, 0, 5000},    // an unreadable processor count counts as one
	}
	for _, tc := range cases {
		if got := jobCPURate(tc.percent, tc.cpus); int(got) != tc.want {
			t.Errorf("jobCPURate(%d, %d) = %d, want %d", tc.percent, tc.cpus, got, tc.want)
		}
	}
}
