//go:build !windows

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// The cleanup helper signals every process of a user id, so it takes only the
// ids of sandboxed runs.
func TestSandboxReapTakesOnlyTheIDsOfRuns(t *testing.T) {
	for _, arg := range []string{"", "x", "-1", "0", "1000", "65534", "4294967295",
		strconv.FormatUint(uint64(sandboxIDMin)-1, 10), strconv.FormatUint(uint64(sandboxIDMax)+1, 10)} {
		if id, err := sandboxReapID(arg); err == nil {
			t.Errorf("%q was accepted as %d", arg, id)
		}
	}
	for _, id := range []uint32{sandboxIDMin, sandboxIDMax} {
		if got, err := sandboxReapID(strconv.FormatUint(uint64(id), 10)); err != nil || got != id {
			t.Errorf("%d = %d %v", id, got, err)
		}
	}
	if sandboxIDMin <= 2000200000 {
		t.Error("the range overlaps the ids SSSD gives to directory accounts")
	}
}

// Without the right to change user the helper stops before it signals anybody:
// this test, run by the same user, is still here afterwards.
func TestSandboxReapHelperNeedsToChangeIdentity(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can change identity; the root test covers it")
	}
	for _, own := range []uint32{sandboxIDMin + 1, sandboxIDMin} {
		out, err := exec.Command(os.Args[0], sandboxReapArg,
			strconv.FormatUint(uint64(sandboxIDMin), 10), strconv.FormatUint(uint64(own), 10)).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "sandbox cleanup failed") {
			t.Fatalf("helper = %v %s", err, out)
		}
	}
}

// Root only: what a run left behind may fight the cleanup. Here processes of the
// run stop, without a pause, every process that starts after them, which is how
// they would hold a helper they may signal until its time is up.
func TestSandboxCleanupCannotBeStoppedByTheRun(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("needs perl")
	}
	const run, own, neighbour = sandboxIDMin + 100, sandboxIDMin + 101, sandboxIDMin + 102
	start := func(id uint32, program string) (int, io.WriteCloser) {
		t.Helper()
		cmd := exec.Command("perl", "-e", program)
		cmd.Dir = "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: id, Gid: id}}
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := cmd.Process.Pid
		t.Cleanup(func() { in.Close(); _ = syscall.Kill(pid, syscall.SIGKILL); _, _ = syscall.Wait4(pid, nil, 0, nil) })
		return pid, in
	}
	// waitFor reports whether the child gets to the state asked for in time.
	waitFor := func(pid int, want func(syscall.WaitStatus) bool, limit time.Duration) bool {
		for end := time.Now().Add(limit); ; time.Sleep(10 * time.Millisecond) {
			var ws syscall.WaitStatus
			if got, err := syscall.Wait4(pid, &ws, syscall.WNOHANG|syscall.WUNTRACED, nil); err == nil && got == pid && want(ws) {
				return true
			}
			if time.Now().After(end) {
				return false
			}
		}
	}
	// WaitStatus.Stopped is false on macOS when the signal was SIGSTOP.
	stopped := func(ws syscall.WaitStatus) bool { return ws&0xff == 0x7f }
	bystander, _ := start(neighbour, "sleep 60")
	var attackers []int
	var orders []io.Writer
	for i := 0; i < 4; i++ {
		pid, in := start(run, `my $first = <STDIN>; while (1) { for my $p ($first .. $first + 400) { kill "STOP", $p } }`)
		attackers, orders = append(attackers, pid), append(orders, in)
	}
	// The control: a process of the run's id, as the helper would be, is held. It
	// is started before the attack: stopped between its change of user and its
	// exec, it would hold this test as well.
	victim, _ := start(run, "sleep 60")
	for _, order := range orders {
		if _, err := fmt.Fprintln(order, victim); err != nil {
			t.Fatal(err)
		}
	}
	if !waitFor(victim, stopped, 10*time.Second) {
		t.Fatal("control: the attackers did not stop a process of their own id, so they prove nothing")
	}

	if err := endProcessesOf(run, own); err != nil {
		t.Errorf("the run held the cleanup up: %v", err)
	}
	for _, pid := range append(attackers, victim) {
		if !waitFor(pid, syscall.WaitStatus.Signaled, 2*time.Second) {
			t.Errorf("process %d outlived the cleanup", pid)
		}
	}
	if waitFor(bystander, func(syscall.WaitStatus) bool { return true }, 100*time.Millisecond) {
		t.Error("the cleanup reached a process of another run")
	}
}

func TestCountProcessesOfSeesOurOwn(t *testing.T) {
	n, err := countProcessesOf(uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatal("this process was not counted")
	}
	if n, err := countProcessesOf(sandboxIDMax); err != nil || n != 0 {
		t.Fatalf("an unused id has %d processes (%v)", n, err)
	}
}

// A script must not be readable in the process list, where every local user,
// and so every other sandboxed script, can see it.
func TestShellScriptsAreNotOnTheCommandLine(t *testing.T) {
	const secret = "S3cret-On-The-Command-Line"
	for _, shell := range []string{"sh", "bash"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s is not installed", shell)
			continue
		}
		for _, mode := range []string{protocol.ExecSandboxed, protocol.ExecElevated} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			// args is of the shell itself; the second line proves the script ran.
			code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: shell, Mode: mode, Script: "ps -o args= -p $$\necho \"ran:" + secret + "\" | tr a-z A-Z\nexit 7"})
			cancel()
			if code != 7 || !strings.Contains(stdout, "RAN:") {
				t.Fatalf("%s %s: code=%d stdout=%q stderr=%q", shell, mode, code, stdout, stderr)
			}
			if strings.Contains(stdout, secret) {
				t.Errorf("%s %s: the script text is on the command line: %q", shell, mode, stdout)
			}
		}
	}
}

// An elevated script is sent to fix a full disk too, so it runs even when its
// file cannot be written.
func TestElevatedShellScriptRunsWhenItCannotBeStaged(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Mode: protocol.ExecElevated, Script: "echo fixed"}); code != 0 || strings.TrimSpace(stdout) != "fixed" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// The staged file is the agent's alone and goes with the run.
func TestElevatedShellScriptFileIsPrivateAndRemoved(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	args, cleanup := elevatedShellArgs("sh", "true")
	if len(args) != 1 || filepath.Dir(args[0]) != dir {
		t.Fatalf("args = %v", args)
	}
	if info, err := os.Stat(args[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("staged file: %v %v", info, err)
	}
	cleanup()
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// chown must land on the link, never on what the link names: the directory it
// works in may belong to an account with processes of its own.
func TestChownToAccountDoesNotFollowLinks(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
		t.Fatal(err)
	}
	me := &sandboxAccount{uid: uint32(os.Getuid()), gid: uint32(os.Getgid())}
	if err := chownToAccount(link, me); err != nil {
		t.Fatalf("the link was followed to a file that does not exist: %v", err)
	}
}

// Root only: a process that leaves its group with setsid is still ended with
// the run, where nothing but the user id tells it belongs to it (macOS, and
// Linux without cgroup v2). It is started twice over so that its parent is gone
// as well. An elevated run keeps what it leaves behind, which also shows that
// the probe does detach.
func TestSandboxEndsProcessesThatLeftTheirGroup(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs the agent running as root, as installed")
	}
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("needs perl to call setsid")
	}
	withoutScriptCgroups(t)
	script := `perl -e 'use POSIX; pipe(R, W); if (!fork) { POSIX::setsid(); if (!fork) { close R; print W "$$\n"; close W; open STDIN, "</dev/null"; open STDOUT, ">/dev/null"; open STDERR, ">/dev/null"; sleep 120; } exit 0; } close W; print scalar <R>;'`
	run := func(mode string) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		code, stdout, stderr := runScriptSpec(ctx, scriptSpec{Shell: "sh", Mode: mode, Script: script})
		pid, err := strconv.Atoi(strings.TrimSpace(stdout))
		if code != 0 || err != nil || pid <= 1 {
			t.Fatalf("%s probe: code=%d stdout=%q stderr=%q", mode, code, stdout, stderr)
		}
		return pid
	}
	if pid := run(protocol.ExecSandboxed); syscall.Kill(pid, 0) == nil {
		// It may still be a zombie until init collects it.
		time.Sleep(time.Second)
		if syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("process %d outlived the sandboxed run", pid)
		}
	}
	pid := run(protocol.ExecElevated)
	if syscall.Kill(pid, 0) != nil {
		t.Error("control: the detached process did not outlive an elevated run, so the probe proves nothing")
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)

	// The id is free again for another run.
	sandboxIDsInUse.Lock()
	defer sandboxIDsInUse.Unlock()
	if len(sandboxIDsInUse.ids) != 0 {
		t.Errorf("%d ids are still held", len(sandboxIDsInUse.ids))
	}
}
