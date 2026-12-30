//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows a script runs inside a Job Object of its own. The process is
// created suspended, placed in the job, and only then released to run, so
// nothing it starts, however early, is outside the job.
//
// The job carries the process and memory caps and JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE:
// ending the run by timeout or cancel terminates the whole tree at once (a
// stuck installer's helpers included, which the process's own handle never
// reaches), and so does the agent going away, since the system closes its
// handles then. A run that ends on its own clears that flag before closing the
// job, so a helper the script left running on purpose lives on, still under the
// job's caps.

var (
	procNtResumeProcess         = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")
	procSetInformationJobObject = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetInformationJobObject")
)

// setJobInformation hands info to a Job Object. windows.SetInformationJobObject
// takes the address as a number, which goes stale when the caller's stack moves
// before the system reads it; Call keeps what a pointer among its arguments
// refers to in place.
func setJobInformation[T any](job windows.Handle, class uint32, info *T) error {
	r, _, err := procSetInformationJobObject.Call(uintptr(job), uintptr(class),
		uintptr(unsafe.Pointer(info)), unsafe.Sizeof(*info))
	if r == 0 {
		return err
	}
	return nil
}

func currentScriptLimits() scriptLimits {
	return scriptLimitsWith(defaultScriptLimits(defaultMaxScriptProcessesWindows), os.Getenv)
}

// killTreeWithTaskkill is what ended a run before job objects, and what still
// does on a machine where one cannot be created: it follows parent links, so
// a process whose parent already exited is missed.
func killTreeWithTaskkill(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
		}
		return nil
	}
}

// Job Object UI restrictions applied to sandboxed runs so a script cannot
// access the clipboard, desktop, global atoms, display settings, or log off /
// shut down Windows via ExitWindowsEx.
const (
	jobObjectInfoBasicUIRestrictions = 4
	jobObjectUILimitHandles          = 0x00000001
	jobObjectUILimitReadClipboard    = 0x00000002
	jobObjectUILimitWriteClipboard   = 0x00000004
	jobObjectUILimitSystemParameters = 0x00000008
	jobObjectUILimitDisplaySettings  = 0x00000010
	jobObjectUILimitGlobalAtoms      = 0x00000020
	jobObjectUILimitDesktop          = 0x00000040
	jobObjectUILimitExitWindows      = 0x00000080
	jobObjectUILimitAll              = jobObjectUILimitHandles | jobObjectUILimitReadClipboard |
		jobObjectUILimitWriteClipboard | jobObjectUILimitSystemParameters |
		jobObjectUILimitDisplaySettings | jobObjectUILimitGlobalAtoms |
		jobObjectUILimitDesktop | jobObjectUILimitExitWindows
)

type jobObjectBasicUIRestrictions struct {
	UIRestrictionsClass uint32
}

func containScriptWith(cmd *exec.Cmd, limits scriptLimits, strict bool) (containment, error) {
	killTreeWithTaskkill(cmd)
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		if strict {
			return nil, fmt.Errorf("cannot create sandbox job object: %w", err)
		}
		logLimitsUnavailable("cannot create a job object: " + err.Error())
		return noContainment{}, nil
	}
	c := &jobContainment{job: job, limits: limits, strict: strict}
	if err := c.setLimits(true); err != nil {
		_ = windows.CloseHandle(job)
		if strict {
			return nil, fmt.Errorf("cannot set sandbox job object limits: %w", err)
		}
		logLimitsUnavailable("cannot set the job object's limits: " + err.Error())
		return noContainment{}, nil
	}
	if strict {
		ui := jobObjectBasicUIRestrictions{UIRestrictionsClass: jobObjectUILimitAll}
		if err := setJobInformation(c.job, jobObjectInfoBasicUIRestrictions, &ui); err != nil {
			_ = windows.CloseHandle(job)
			return nil, fmt.Errorf("cannot set sandbox job UI restrictions: %w", err)
		}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	cmd.Cancel = func() error {
		// The job ends the tree; killing the process too covers the moment
		// before it was placed in the job, when the job is still empty.
		err := windows.TerminateJobObject(job, 1)
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return err
	}
	return c, nil
}

// jobContainment is one run's Job Object.
type jobContainment struct {
	job    windows.Handle
	limits scriptLimits
	strict bool
}

// setLimits writes the job's limits, with or without kill-on-close.
func (c *jobContainment) setLimits(killOnClose bool) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if killOnClose {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	}
	if c.limits.MaxProcesses > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
		info.BasicLimitInformation.ActiveProcessLimit = uint32(c.limits.MaxProcesses)
	}
	if c.limits.MaxMemoryBytes > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(c.limits.MaxMemoryBytes)
	}
	if err := setJobInformation(c.job, windows.JobObjectExtendedLimitInformation, &info); err != nil {
		return err
	}
	if c.limits.MaxCPUPercent > 0 {
		rate := jobObjectCPURateControlInformation{
			ControlFlags: jobObjectCPURateControlEnable | jobObjectCPURateControlHardCap,
			CPURate:      jobCPURate(c.limits.MaxCPUPercent, runtime.NumCPU()),
		}
		if err := setJobInformation(c.job, windows.JobObjectCpuRateControlInformation, &rate); err != nil {
			return fmt.Errorf("cannot set the script's CPU cap: %w", err)
		}
	}
	return nil
}

// jobObjectCPURateControlInformation is JOBOBJECT_CPU_RATE_CONTROL_INFORMATION
// with its union read as the CpuRate member.
type jobObjectCPURateControlInformation struct {
	ControlFlags uint32
	CPURate      uint32
}

const (
	jobObjectCPURateControlEnable  = 0x1
	jobObjectCPURateControlHardCap = 0x4
)

// jobCPURate converts a cap in percent of one processor into what a Job Object
// takes: hundredths of a percent of all the machine's processors, between 1 and
// 10000.
func jobCPURate(percent, cpus int) uint32 {
	if cpus < 1 {
		cpus = 1
	}
	rate := percent * 100 / cpus
	return uint32(min(max(rate, 1), 10000))
}

// attach places the suspended process in the job and lets it run. For strict
// (sandboxed) runs, failing to assign the process to the job fails closed and
// never resumes it; for elevated runs it logs and resumes so an endpoint with
// broken Job Objects can still be managed.
func (c *jobContainment) attach(p *os.Process) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME,
		false, uint32(p.Pid))
	if err != nil {
		return fmt.Errorf("cannot open the script's process: %w", err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(c.job, process); err != nil {
		if c.strict {
			return fmt.Errorf("cannot place sandboxed process in job object: %w", err)
		}
		log.Printf("script resource limits are not in force for this run: cannot place the process in its job object: %v", err)
	}
	if status, _, _ := procNtResumeProcess.Call(uintptr(process)); status != 0 {
		return fmt.Errorf("cannot start the script's process (NtResumeProcess status %#x)", status)
	}
	return nil
}

func (c *jobContainment) resourceBounded() bool { return true }

// endsWholeTree: the job allows no breakaway and dies with its handle.
func (*jobContainment) endsWholeTree() bool { return true }

// release closes the job. For elevated scripts kill-on-close is cleared first
// so helpers left running on purpose survive normal exit; for sandboxed scripts
// kill-on-close stays active so no orphan background process can outlive the
// sandboxed run.
func (c *jobContainment) release() {
	if !c.strict {
		_ = c.setLimits(false)
	}
	_ = windows.CloseHandle(c.job)
}
