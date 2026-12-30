// Package proc runs external commands so that cancelling one stops every process it
// started, not just the direct child.
package proc

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Run is cmd.Run for a command made with exec.CommandContext, except that when the
// context is done the command's whole process tree is killed. Set cmd.WaitDelay to stop
// waiting for output a stray child holds open.
//
// The tree is tracked with a job object. Killing only the direct child isn't enough even
// for plain Git commands: the git.exe that Git for Windows puts on PATH is a small wrapper
// that starts the real one. The job doesn't use JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
// because a command that finishes normally may leave a helper running on purpose, such as
// Git's fsmonitor daemon.
func Run(cmd *exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create job object: %w", err)
	}
	defer windows.CloseHandle(job)

	// Start suspended, so the command can't start children before it is in the job.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP,
	}
	inJob := make(chan struct{})
	cmd.Cancel = func() error {
		<-inJob // the context can end while the process is still being added
		return windows.TerminateJobObject(job, 1)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err = addToJobAndResume(job, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
	}
	close(inJob)
	if waitErr := cmd.Wait(); err == nil {
		err = waitErr
	}
	return err
}

func addToJobAndResume(job windows.Handle, pid uint32) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return fmt.Errorf("add process %d to job object: %w", pid, err)
	}
	return resume(pid)
}

// resume starts a process created with CREATE_SUSPENDED. os/exec doesn't expose the
// handle of the main thread, so look it up and resume the suspended thread (ignoring any
// non-suspended thread an external hook may have injected).
func resume(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; {
		if entry.OwnerProcessID == pid {
			thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if openErr != nil {
				return fmt.Errorf("open main thread of process %d: %w", pid, openErr)
			}
			prev, resumeErr := windows.ResumeThread(thread)
			windows.CloseHandle(thread)
			if resumeErr != nil {
				return fmt.Errorf("resume process %d: %w", pid, resumeErr)
			}
			if prev > 0 {
				return nil
			}
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		err = windows.Thread32Next(snapshot, &entry)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("list threads: %w", err)
	}
	return fmt.Errorf("main thread of process %d not found", pid)
}
