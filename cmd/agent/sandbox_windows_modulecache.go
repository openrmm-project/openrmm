//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// PowerShell keeps what each installed module contains in a cache in the
// account's profile, or where PSModuleAnalysisCachePath says. A sandboxed run
// cannot open the agent account's profile, and without the cache PowerShell
// reads the modules again to find the first command a script uses: 12 to 22
// seconds as SYSTEM on a Windows server, against 0.3 with it. So each run gets
// its own copy. Runs never share one, or a script could change which module the
// next script's commands come from.
const (
	moduleCacheVariable = "PSModuleAnalysisCachePath"
	// moduleCacheHeader starts every such cache.
	moduleCacheHeader = "PSMODULECACHE"
	// maxModuleCacheBytes bounds what is copied for each run. A cache that
	// covers a server with many modules is a few megabytes.
	maxModuleCacheBytes = 32 << 20
)

// moduleCacheIn is where Windows PowerShell keeps the cache under a local
// application data folder.
func moduleCacheIn(localAppData string) string {
	return filepath.Join(localAppData, "Microsoft", "Windows", "PowerShell", "ModuleAnalysisCache")
}

// giveModuleCache copies the agent account's cache into a run's directory. A
// run without it is slower and otherwise the same, so a failure does not stop it.
func giveModuleCache(jobDir string) {
	src := os.Getenv(moduleCacheVariable)
	if src == "" {
		local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
		if err != nil {
			log.Printf("sandbox: no PowerShell module cache: %v", err)
			return
		}
		src = moduleCacheIn(local)
	}
	if err := copyModuleCache(src, moduleCacheIn(jobDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("sandbox: no PowerShell module cache: %v", err)
	}
}

// copyModuleCache copies src to dst if it is a PowerShell module cache. The
// agent reads it with its own rights and the script can read the copy, so
// anything else, such as a file the path was redirected to, is refused.
func copyModuleCache(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	data, err := io.ReadAll(io.LimitReader(in, maxModuleCacheBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxModuleCacheBytes {
		return fmt.Errorf("%s is larger than %d bytes", src, maxModuleCacheBytes)
	}
	if !bytes.HasPrefix(data, []byte(moduleCacheHeader)) {
		return fmt.Errorf("%s is not a PowerShell module cache", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}
