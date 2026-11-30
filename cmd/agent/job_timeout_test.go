package main

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

func TestJobExecutionTimeout(t *testing.T) {
	cases := []struct {
		in   int
		want time.Duration
	}{
		{0, 10 * time.Minute},        // legacy server omitted field
		{-1, 10 * time.Minute},       // malformed negative
		{4, 10 * time.Minute},        // below min bound
		{5, 5 * time.Second},         // min bound
		{600, 10 * time.Minute},      // default
		{7200, 2 * time.Hour},        // long backup
		{86400, 24 * time.Hour},      // max bound
		{86401, 10 * time.Minute},    // above max bound
		{math.MaxInt, 10 * time.Minute}, // overflow guard
	}
	for _, tc := range cases {
		if got := jobExecutionTimeout(tc.in); got != tc.want {
			t.Errorf("jobExecutionTimeout(%d) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestRunJobEnforcesConfiguredTimeout(t *testing.T) {
	var seenSec int
	prevTimeout := jobTimeout
	jobTimeout = func(timeoutSec int) time.Duration {
		seenSec = timeoutSec
		return 40 * time.Millisecond
	}
	t.Cleanup(func() { jobTimeout = prevTimeout })

	prevScript := runJobScript
	runJobScript = func(ctx context.Context, _, _ string) (int, string, string) {
		<-ctx.Done()
		return 0, "partial", "working"
	}
	t.Cleanup(func() { runJobScript = prevScript })

	a := newDedupeAgent(t, filepath.Join(t.TempDir(), "state"))
	a.runJob(protocol.JobMsg{JobID: "timeout-job", Type: "run_script", Shell: "bash", Script: "sleep 60", TimeoutSec: 7200})

	if seenSec != 7200 {
		t.Fatalf("jobTimeout received %d, want 7200", seenSec)
	}
	res := queuedResult(t, a)
	if res.Success {
		t.Fatalf("timed out job reported Success=true: %+v", res)
	}
	if res.ExitCode == 0 {
		t.Fatalf("timed out job reported ExitCode=0: %+v", res)
	}
	if !strings.Contains(res.Stderr, "[timed out after 40ms]") {
		t.Fatalf("stderr = %q, want [timed out after 40ms]", res.Stderr)
	}
	if res.Stdout != "partial" {
		t.Fatalf("stdout = %q, want partial", res.Stdout)
	}
}

func TestRunJobSucceedsBeforeDeadline(t *testing.T) {
	prevTimeout := jobTimeout
	jobTimeout = func(timeoutSec int) time.Duration {
		return 2 * time.Second
	}
	t.Cleanup(func() { jobTimeout = prevTimeout })

	prevScript := runJobScript
	runJobScript = func(ctx context.Context, _, _ string) (int, string, string) {
		if _, ok := ctx.Deadline(); !ok {
			return 1, "", "missing deadline"
		}
		return 0, "ok", ""
	}
	t.Cleanup(func() { runJobScript = prevScript })

	a := newDedupeAgent(t, filepath.Join(t.TempDir(), "state"))
	a.runJob(protocol.JobMsg{JobID: "fast-job", Type: "run_script", Shell: "bash", Script: "echo ok", TimeoutSec: 3600})

	res := queuedResult(t, a)
	if !res.Success || res.ExitCode != 0 || res.Stderr != "" || res.Stdout != "ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
}
