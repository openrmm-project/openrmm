package main

import (
	"context"
	"os/exec"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// verifyReaperIsUnprivileged has nothing to add on macOS: there are no
// capabilities, and the caller has already checked the ids.
func verifyReaperIsUnprivileged(int) error { return nil }

// endSandboxSession asks launchd to drop the per-user domain of the id. A
// script can register a job there, which launchd would start again each time it
// is stopped. There is normally no such domain, and the error says so.
func endSandboxSession(id uint32) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "/bin/launchctl", "bootout", "user/"+strconv.FormatUint(uint64(id), 10)).Run()
}

// darwinZombie is SZOMB of sys/proc.h.
const darwinZombie = 5

// countProcessesOf counts the processes that run as id, by effective or by real
// user id, zombies aside.
func countProcessesOf(id uint32) (int, error) {
	n, err := unixIDToInt(id)
	if err != nil {
		return 0, err
	}
	seen := map[int32]bool{}
	for _, name := range []string{"kern.proc.uid", "kern.proc.ruid"} {
		procs, err := unix.SysctlKinfoProcSlice(name, n)
		if err != nil {
			return 0, err
		}
		for i := range procs {
			if procs[i].Proc.P_stat != darwinZombie {
				seen[procs[i].Proc.P_pid] = true
			}
		}
	}
	return len(seen), nil
}
