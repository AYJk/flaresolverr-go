//go:build linux

package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

// startChildSubreaper registers this process as a Linux child subreaper so
// orphaned Chromium grandchildren (renderer, GPU, crashpad, utility processes
// left behind when --no-zygote parent exits) are reparented here and reaped
// via Wait4 without racing os/exec.Cmd.Wait() on direct process-group leaders.
func startChildSubreaper() func() {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		log.Warn().Err(err).Msg("Failed to set PR_SET_CHILD_SUBREAPER; relying on PID 1 init for orphan reaping")
		return func() {}
	}

	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh, syscall.SIGCHLD)

	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		myPID := os.Getpid()
		seenLeaders := make(map[int]time.Time)

		reap := func() {
			statFiles, err := filepath.Glob("/proc/[0-9]*/stat")
			if err != nil {
				return
			}
			now := time.Now()
			activeLeaders := make(map[int]struct{})

			for _, path := range statFiles {
				data, readErr := os.ReadFile(path)
				if readErr != nil {
					continue
				}
				pid, ppid, pgid, isZombie, ok := parseZombieStat(data)
				if !ok || !isZombie || ppid != myPID {
					continue
				}

				// Direct children started via go-rod / exec.Cmd use Setpgid=true
				// (pgid == pid) and have a dedicated cmd.Wait() goroutine. Give
				// cmd.Wait() a 2s grace window before reaping a stranded leader.
				// Reparented Chromium grandchildren have pgid != pid and can be
				// reaped immediately.
				if pgid == pid {
					activeLeaders[pid] = struct{}{}
					firstSeen, seen := seenLeaders[pid]
					if !seen {
						seenLeaders[pid] = now
						continue
					}
					if now.Sub(firstSeen) < 2*time.Second {
						continue
					}
				}

				var ws unix.WaitStatus
				wpid, waitErr := unix.Wait4(pid, &ws, unix.WNOHANG, nil)
				if waitErr == nil && wpid == pid {
					delete(seenLeaders, pid)
					log.Debug().Int("pid", pid).Int("pgid", pgid).Msg("Reaped orphaned zombie subprocess")
				}
			}

			for pid := range seenLeaders {
				if _, stillZombie := activeLeaders[pid]; !stillZombie {
					delete(seenLeaders, pid)
				}
			}
		}

		for {
			select {
			case <-stopCh:
				return
			case <-sigCh:
				reap()
			case <-ticker.C:
				reap()
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			signal.Stop(sigCh)
			close(stopCh)
			wg.Wait()
		})
	}
}
