//go:build !windows && !linux

package main

import "testing"

// withoutScriptCgroups has nothing to turn off: only Linux has cgroups.
func withoutScriptCgroups(*testing.T) {}
