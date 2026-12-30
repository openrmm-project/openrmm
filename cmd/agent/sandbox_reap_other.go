//go:build !windows && !linux && !darwin

package main

import "errors"

var errNoReaper = errors.New("ending processes by user id is not supported on this system")

func setReaperIDs(int, int) error { return errNoReaper }

func verifyReaper(int, int) error { return errNoReaper }

func endSandboxSession(uint32) {}

// countProcessesOf is not available here, so an id is never given to a second
// run: nothing can tell that the first one left nothing behind.
func countProcessesOf(uint32) (int, error) {
	return 0, errors.New("listing processes by user id is not supported on this system")
}
