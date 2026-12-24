//go:build unix

package upgrade

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"syscall"
)

// plausibleGroup is false for the numbers that a damaged or edited run file could
// hold. kill(-1) signals every process that the user may signal, and kill(0)
// the own group: neither is a service that this job spawned.
func plausibleGroup(pid int) bool { return pid > 1 && pid != syscall.Getpgrp() }

// groupAlive says that a process group has a member. EPERM means a member that
// another user owns: it exists.
func groupAlive(pid int) bool {
	if !plausibleGroup(pid) {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// signalGroup sends SIGTERM (or SIGKILL) to the process group.
func signalGroup(pid int, kill bool) error {
	if !plausibleGroup(pid) {
		return fmt.Errorf("upgrade: the run file names process group %d, which is not a service of this stack; nothing was signalled", pid)
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// spawnDetached starts a service as its own process group leader, with its
// output appended to the log, and returns its pid.
func spawnDetached(sp specFile) (int, error) {
	cmd := exec.Command(sp.Cmd, sp.Args...)
	cmd.Dir = sp.Cwd
	keys := make([]string, 0, len(sp.Env))
	for k := range sp.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+sp.Env[k])
	}
	if sp.Log != "" {
		f, err := os.OpenFile(sp.Log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, err
		}
		defer func() { _ = f.Close() }()
		cmd.Stdout, cmd.Stderr = f, f
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	// The process is left to run: its parent is the job, which ends soon, and the
	// system takes it over. Release the handle.
	_ = cmd.Process.Release()
	return pid, nil
}
