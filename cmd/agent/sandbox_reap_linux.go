package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// setReaperIDs changes the user ids of the whole process at once.
func setReaperIDs(real, effective int) error {
	return unix.Setresuid(real, effective, real)
}

// verifyReaper proves the helper has those ids and no capability left that
// would let its signal reach anybody else's process. The change of user id
// leaves the inheritable set alone, and some container runtimes start the agent
// with one.
func verifyReaper(real, effective int) error {
	if err := clearCapabilities(); err != nil {
		return err
	}
	if r, e, s := unix.Getresuid(); r != real || e != effective || s != real {
		return fmt.Errorf("user ids are %d/%d/%d, not %d/%d/%d", r, e, s, real, effective, real)
	}
	return verifyPowerless(real)
}

// endSandboxSession has nothing to do on Linux: a user id without an account
// has no session manager that would start its processes again.
func endSandboxSession(uint32) {}

// countProcessesOf counts the processes that run as id, zombies aside.
func countProcessesOf(id uint32) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "status"))
		if err != nil {
			continue // it ended while we looked
		}
		if statusRunsAs(string(raw), id) {
			n++
		}
	}
	return n, nil
}

// statusRunsAs reports whether a /proc/<pid>/status text is of a live process
// with id among its real, effective, saved and filesystem user ids. The owner
// of the /proc directory does not tell: a process may hide behind root there.
func statusRunsAs(status string, id uint32) bool {
	want, match := strconv.FormatUint(uint64(id), 10), false
	for _, line := range strings.Split(status, "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		switch name {
		case "State":
			if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
				return false
			}
		case "Uid":
			for _, f := range fields {
				match = match || f == want
			}
		}
	}
	return match
}
