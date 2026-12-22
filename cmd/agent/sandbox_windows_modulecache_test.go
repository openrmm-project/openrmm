//go:build windows

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/protocol"
)

// A sandboxed run reads its own copy of the agent account's module cache, and
// only a module cache is ever copied: the agent reads the file with rights the
// script does not have.
func TestSandboxedWindowsRunGetsItsOwnModuleCache(t *testing.T) {
	const content = moduleCacheHeader + " of the agent's account"
	for _, tc := range []struct{ name, content, want string }{
		{"module cache", content, content},
		{"another file", "SECRET=1 " + moduleCacheHeader, "NONE"},
		{"no file", "", "NONE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "source")
			if tc.content != "" {
				if err := os.WriteFile(src, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(moduleCacheVariable, src)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			// No cmdlet: PowerShell would open the cache itself.
			code, stdout, stderr := runScriptSpec(ctx, scriptSpec{
				Shell: "powershell",
				Script: `$p = $env:PSModuleAnalysisCachePath
[Console]::Out.WriteLine('PATH=' + $p)
[Console]::Out.WriteLine('TEMP=' + $env:TEMP)
if ([System.IO.File]::Exists($p)) { [Console]::Out.WriteLine('CACHE=' + [System.IO.File]::ReadAllText($p)) } else { [Console]::Out.WriteLine('CACHE=NONE') }`,
				Mode: protocol.ExecSandboxed,
			})
			vals := map[string]string{}
			for _, line := range strings.Split(stdout, "\n") {
				if k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), "="); ok {
					vals[k] = v
				}
			}
			if code != 0 || vals["CACHE"] != tc.want {
				t.Errorf("code=%d stdout=%q stderr=%q, want CACHE=%q", code, stdout, stderr, tc.want)
			}
			if vals["TEMP"] == "" || vals["PATH"] != moduleCacheIn(vals["TEMP"]) {
				t.Errorf("the cache is not in the run's directory: %q", stdout)
			}
		})
	}
}

func TestSandboxModuleCacheCopyIsBounded(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "copy", "cache")
	refused := func(what, src string) {
		t.Helper()
		if err := copyModuleCache(src, dst); err == nil {
			t.Errorf("%s was copied", what)
		}
		if _, err := os.Stat(dst); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s left a copy: %v", what, err)
		}
	}
	if err := os.WriteFile(src, []byte(moduleCacheHeader), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(src, maxModuleCacheBytes+1); err != nil {
		t.Fatal(err)
	}
	refused("a file over the limit", src)
	refused("a device", "NUL")
	refused("a directory", dir)
	if err := os.Truncate(src, maxModuleCacheBytes); err != nil {
		t.Fatal(err)
	}
	if err := copyModuleCache(src, dst); err != nil {
		t.Errorf("a file at the limit was refused: %v", err)
	}
}
