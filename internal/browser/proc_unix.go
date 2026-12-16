//go:build !windows

package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
)

const staleTempDirAge = 10 * time.Minute

// SetProcessGroup places cmd in its own process group so all child and
// grandchild processes (Chromium renderers, GPU, utility processes) can be
// terminated together via KillProcessGroup.
func SetProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// KillProcessGroup sends SIGKILL to the process group led by pid (when it is
// distinct from our own process group) as well as pid itself.
func KillProcessGroup(pid int) {
	if pid <= 1 {
		return
	}
	if pid != syscall.Getpgrp() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// cleanStaleTempDirs removes orphaned Rod/Chromium user-data directories left
// behind by crashed browser processes without touching live parallel browsers.
func cleanStaleTempDirs() {
	hostname, _ := os.Hostname()
	now := time.Now()
	roots := []struct {
		dir    string
		prefix string
	}{
		{dir: filepath.Join(os.TempDir(), "rod", "user-data"), prefix: ""},
		{dir: "/tmp/rod/user-data", prefix: ""},
		{dir: "/tmp/rod", prefix: "user-data"},
		{dir: os.TempDir(), prefix: "rod-user-data-"},
		{dir: os.TempDir(), prefix: "flaresolverr-bypass-"},
	}

	seen := make(map[string]struct{})
	removed := 0
	for _, root := range roots {
		entries, err := os.ReadDir(root.dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			if root.prefix != "" && !strings.HasPrefix(entry.Name(), root.prefix) {
				continue
			}
			fullPath := filepath.Join(root.dir, entry.Name())
			if _, dup := seen[fullPath]; dup {
				continue
			}
			seen[fullPath] = struct{}{}

			if isOrphanProfileDir(fullPath, hostname, now) {
				if removeErr := os.RemoveAll(fullPath); removeErr == nil {
					removed++
				}
			}
		}
	}
	if removed > 0 {
		log.Info().Int("count", removed).Msg("Cleaned up orphaned Chromium temporary profile directories")
	}
}

func isOrphanProfileDir(dir, hostname string, now time.Time) bool {
	lockTarget, err := os.Readlink(filepath.Join(dir, "SingletonLock"))
	if err == nil && lockTarget != "" {
		if idx := strings.LastIndexByte(lockTarget, '-'); idx > 0 {
			lockHost := lockTarget[:idx]
			lockPID, parseErr := strconv.Atoi(lockTarget[idx+1:])
			if parseErr == nil && lockPID > 1 && (hostname == "" || lockHost == hostname) {
				// ESRCH means the owning Chromium process no longer exists.
				return syscall.Kill(lockPID, 0) == syscall.ESRCH
			}
		}
		return false
	}

	info, statErr := os.Stat(dir)
	if statErr != nil {
		return false
	}
	return now.Sub(info.ModTime()) > staleTempDirAge
}
