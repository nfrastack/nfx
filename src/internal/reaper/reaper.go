// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// orphan reaper loop for pid1
package reaper

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

func IsInit() bool { return os.Getpid() == 1 }

func Start() {
	if !IsInit() {
		return
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGCHLD)
	go func() {
		for range ch {
			reap()
		}
	}()
}

func reap() {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if pid <= 0 || err != nil {
			return
		}
		mu.Lock()
		reaped[pid] = reapedEntry{status: status, at: time.Now()}
		// Orphans are reaped here too; keep the cache short-lived so a
		// recycled pid cannot inherit a stale status.
		for p, e := range reaped {
			if time.Since(e.at) > reapedTTL {
				delete(reaped, p)
			}
		}
		mu.Unlock()
	}
}

var (
	mu     sync.Mutex
	owned  = map[int]struct{}{}
	reaped = map[int]reapedEntry{}
)

const reapedTTL = 10 * time.Second

type reapedEntry struct {
	status syscall.WaitStatus
	at     time.Time
}

func track(pid int) {
	mu.Lock()
	owned[pid] = struct{}{}
	mu.Unlock()
}

func untrack(pid int) (syscall.WaitStatus, bool) {
	mu.Lock()
	defer mu.Unlock()
	e, ok := reaped[pid]
	delete(owned, pid)
	delete(reaped, pid)
	return e.status, ok
}

func isECHILD(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no child processes")
}

func Run(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process == nil {
		return fmt.Errorf("reaper: no process started")
	}
	return Wait(cmd)
}

func Wait(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return fmt.Errorf("reaper: no process to wait for")
	}
	pid := cmd.Process.Pid
	track(pid)
	err := cmd.Wait()
	if err == nil {
		untrack(pid)
		return nil
	}
	if !isECHILD(err) {
		untrack(pid)
		return err
	}
	for i := 0; i < 20; i++ {
		if st, ok := untrackPeek(pid); ok {
			untrack(pid)
			if st.ExitStatus() == 0 {
				return nil
			}
			return fmt.Errorf("exit status %d", st.ExitStatus())
		}
		time.Sleep(10 * time.Millisecond)
	}
	untrack(pid)
	return err
}

func untrackPeek(pid int) (syscall.WaitStatus, bool) {
	mu.Lock()
	defer mu.Unlock()
	e, ok := reaped[pid]
	return e.status, ok
}
