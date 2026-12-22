package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// screenUser identifies the session the sidecar runs in and the person signed
// in to it, or is empty when that session is not the one on the screen: after
// "Switch user", or when Remote Desktop takes the session over.
func screenUser() string {
	var own uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &own); err != nil {
		return ""
	}
	return consoleSessionUser(own, windows.WTSGetActiveConsoleSessionId(), consoleAccount())
}

func consoleSessionUser(own, console uint32, account string) string {
	if own != console || account == "" {
		return ""
	}
	return fmt.Sprintf("%d:%s", own, account)
}
