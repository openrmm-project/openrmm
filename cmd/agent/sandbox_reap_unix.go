//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// Ending a sandboxed run ends everything it started. A cgroup or a Job Object
// does that whatever the script tried. A process group does not: a child that
// calls setsid leaves the group, and outlives the run. That is the case on
// macOS, and on a Linux without cgroup v2.
//
// Each run has a user id of its own there too, so "everything the run started"
// has another exact name: every process of that id. Only the kernel can signal
// them all at once without racing a script that keeps forking, and it does so
// for kill(-1) from a process of that id. A short-lived helper changes to the
// id and makes that one call; the agent then looks for what is left, and
// repeats until nothing is.
//
// A run that uses the shared account of RMM_SANDBOX_USER is not ended this way:
// the account may have other runs, and other processes, that are not this
// run's to stop.

const (
	// sandboxReapWait bounds how long a finished run is chased.
	sandboxReapWait = 5 * time.Second
	// sandboxReapPass bounds one helper: it has the script's id, so the script
	// can stop it.
	sandboxReapPass = 2 * time.Second
	// sandboxReapPause is the wait between two passes.
	sandboxReapPause = 20 * time.Millisecond
)

// sandboxReapID reads the helper's argument. Only an id from the range of
// per-run identities is accepted: a kill(-1) as anybody else would stop
// processes that have nothing to do with a sandboxed run.
func sandboxReapID(arg string) (uint32, error) {
	n, err := strconv.ParseUint(arg, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid user id %q", arg)
	}
	id := uint32(n)
	if id < sandboxIDMin || id > sandboxIDMax {
		return 0, fmt.Errorf("%d is not the id of a sandboxed run", id)
	}
	return id, nil
}

// runSandboxReap is the helper. It gives up root for the run's id, proves that
// it did, and only then signals every process it may.
func runSandboxReap(arg string) {
	runtime.LockOSThread() // the checks, and the signal, are of one thread
	die := func(err error) {
		fmt.Fprintf(os.Stderr, "sandbox cleanup failed: %v\n", err)
		os.Exit(1)
	}
	id, err := sandboxReapID(arg)
	if err != nil {
		die(err)
	}
	if err := becomeSandboxIdentity(id); err != nil {
		die(err)
	}
	// ESRCH: nothing of that id was running.
	if err := syscall.Kill(-1, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		die(err)
	}
}

// becomeSandboxIdentity changes this process to the id for good. Every step is
// checked by its result as well: while the process can still act as root,
// kill(-1) would stop the whole machine.
func becomeSandboxIdentity(id uint32) error {
	n, err := unixIDToInt(id)
	if err != nil {
		return err
	}
	if err := syscall.Setgroups([]int{}); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(n); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setuid(n); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	if os.Getuid() != n || os.Geteuid() != n || os.Getgid() != n || os.Getegid() != n {
		return errors.New("the change of user id did not take effect")
	}
	if syscall.Setuid(0) == nil || os.Geteuid() == 0 {
		return errors.New("the process can still become root")
	}
	return verifyReaperIsUnprivileged(n)
}

// endSandboxIdentity ends every process that still runs as the id of a finished
// run. An error means some are left, and the id must not be given to another
// run.
func endSandboxIdentity(id uint32) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot locate the cleanup helper: %w", err)
	}
	deadline := time.Now().Add(sandboxReapWait)
	for pass := 0; ; pass++ {
		ctx, cancel := context.WithTimeout(context.Background(), sandboxReapPass)
		cmd := exec.CommandContext(ctx, exe, sandboxReapArg, strconv.FormatUint(uint64(id), 10))
		cmd.Dir, cmd.Env = "/", []string{}
		out, runErr := cmd.CombinedOutput()
		cancel()
		left, err := countProcessesOf(id)
		if err == nil && left == 0 {
			// Whatever became of the helper, what is left is what counts.
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("cannot list the processes of a finished run: %w", err)
			}
			if runErr != nil {
				return fmt.Errorf("%d processes of a finished run remain (%v: %s)", left, runErr, out)
			}
			return fmt.Errorf("%d processes of a finished run remain", left)
		}
		if pass == 0 {
			endSandboxSession(id)
		}
		time.Sleep(sandboxReapPause)
	}
}
