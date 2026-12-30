package main

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == sandboxExecArg {
		runSandboxExec()
		return
	}
	if len(os.Args) == 4 && os.Args[1] == sandboxReapArg {
		runSandboxReap(os.Args[2], os.Args[3])
		return
	}
	os.Exit(m.Run())
}
