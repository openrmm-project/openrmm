package main

import "testing"

func TestConsoleSessionUser(t *testing.T) {
	if got := consoleSessionUser(2, 2, "ana"); got != "2:ana" {
		t.Errorf("session on the screen = %q, want 2:ana", got)
	}
	// Switched away, handed to Remote Desktop, no session on the screen, and
	// nobody signed in.
	for _, tc := range []struct {
		own, console uint32
		account      string
	}{{2, 3, "ana"}, {2, 1, "ana"}, {2, 0xFFFFFFFF, "ana"}, {2, 2, ""}} {
		if got := consoleSessionUser(tc.own, tc.console, tc.account); got != "" {
			t.Errorf("%+v = %q, want none", tc, got)
		}
	}
	// The same session with another person signed in is not the same approver.
	if consoleSessionUser(2, 2, "ana") == consoleSessionUser(2, 2, "bruno") {
		t.Error("two people in one session look the same")
	}
}
