package main

import (
	"os"
	"strconv"
	"syscall"
)

// screenUser is the console user's uid, or empty when that is not the user the
// sidecar runs as: after fast user switching, or at the login window, where
// root owns the console.
func screenUser() string {
	return consoleOwner("/dev/console", os.Getuid())
}

func consoleOwner(console string, uid int) string {
	info, err := os.Stat(console)
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != uid {
		return ""
	}
	return strconv.Itoa(uid)
}
