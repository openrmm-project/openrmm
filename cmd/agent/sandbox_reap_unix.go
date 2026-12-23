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
// for kill(-1) from a process of that id. A short-lived helper takes the id and
// makes that call; the agent then looks for what is left, and repeats until
// nothing is.
//
// The helper takes the id as its effective one alone. Whether a process may be
// signalled depends on its real and saved ids, and those are of an id drawn for
// the helper: what the run left behind cannot stop or end the helper that comes
// to end it.
//
// A run that uses the shared account of RMM_SANDBOX_USER is not ended this way:
// the account may have other runs, and other processes, that are not this
// run's to stop.

const (
	// sandboxReapWait bounds how long a finished run is chased.
	sandboxReapWait = 5 * time.Second
	// sandboxReapPass bounds one helper.
	sandboxReapPass = 2 * time.Second
	// sandboxReapCalls is how often one helper repeats its call: a process that
	// was being created during one is there for the next. On macOS the call ends
	// the helper as well, and the next pass repeats it.
	sandboxReapCalls = 50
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

// runSandboxReap is the helper. It gives up root for the run's id, with own as
// its real one, proves that it did, and only then signals every process it may.
func runSandboxReap(arg, own string) {
	runtime.LockOSThread() // the checks, and the signal, are of one thread
	die := func(err error) {
		fmt.Fprintf(os.Stderr, "sandbox cleanup failed: %v\n", err)
		os.Exit(1)
	}
	id, err := sandboxReapID(arg)
	if err != nil {
		die(err)
	}
	ownID, err := sandboxReapID(own)
	if err != nil {
		die(err)
	}
	if ownID == id {
		die(errors.New("the helper needs an id of its own"))
	}
	if err := takeSandboxIdentity(id, ownID); err != nil {
		die(err)
	}
	for i := 0; i < sandboxReapCalls; i++ {
		if err := syscall.Kill(-1, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return // nothing of that id is running
		} else if err != nil {
			die(err)
		}
		time.Sleep(time.Millisecond)
	}
}

// takeSandboxIdentity gives up root for an effective id of id and a real one of
// own. The result is checked: a process whose real or effective id is root's
// would stop the whole machine with kill(-1).
func takeSandboxIdentity(id, own uint32) error {
	effective, err := unixIDToInt(id)
	if err != nil {
		return err
	}
	real, err := unixIDToInt(own)
	if err != nil {
		return err
	}
	if err := syscall.Setgroups([]int{}); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(real); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := setReaperIDs(real, effective); err != nil {
		return fmt.Errorf("change user id: %w", err)
	}
	if os.Getuid() != real || os.Geteuid() != effective || os.Getgid() != real || os.Getegid() != real {
		return errors.New("the change of user id did not take effect")
	}
	return verifyReaper(real, effective)
}

// endSandboxIdentity ends every process that still runs as the id of a finished
// run. An error means some are left, and the id must not be given to another
// run.
func endSandboxIdentity(id uint32) error {
	helper, releaseHelper, err := allocateSandboxIdentity()
	if err != nil {
		return err
	}
	defer releaseHelper()
	return endProcessesOf(id, helper.uid)
}

// endProcessesOf is endSandboxIdentity with a helper whose own id is given.
func endProcessesOf(id, own uint32) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot locate the cleanup helper: %w", err)
	}
	deadline := time.Now().Add(sandboxReapWait)
	for pass := 0; ; pass++ {
		ctx, cancel := context.WithTimeout(context.Background(), sandboxReapPass)
		cmd := exec.CommandContext(ctx, exe, sandboxReapArg,
			strconv.FormatUint(uint64(id), 10), strconv.FormatUint(uint64(own), 10))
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
