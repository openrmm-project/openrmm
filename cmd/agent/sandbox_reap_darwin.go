package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// setReaperIDs changes the real id first, while the process is still root, and
// then the effective one. The saved id stays root's: macOS has no call that sets
// all three. It gives the process nothing by itself, and nobody but root can
// signal a process that has it.
func setReaperIDs(real, effective int) error {
	if err := syscall.Setreuid(real, 0); err != nil {
		return err
	}
	return syscall.Seteuid(effective)
}

// verifyReaper reads the ids back from the kernel, the saved one included: with
// the run's id there, the run could signal the helper.
func verifyReaper(real, effective int) error {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", os.Getpid())
	if err != nil {
		return fmt.Errorf("read the user ids: %w", err)
	}
	r, e, s := int(p.Eproc.Pcred.P_ruid), int(p.Eproc.Ucred.Uid), int(p.Eproc.Pcred.P_svuid)
	if r != real || e != effective || s == effective {
		return fmt.Errorf("user ids are %d/%d/%d, not %d/%d and another", r, e, s, real, effective)
	}
	return nil
}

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
