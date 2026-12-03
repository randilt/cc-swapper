package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var lockWait = 10 * time.Second

// lock takes a mkdir lock, the same scheme Claude Code's proper-lockfile uses.
func lock(path string, stale time.Duration) error {
	deadline := time.Now().Add(lockWait)
	for {
		err := os.Mkdir(path, 0o700)
		if err == nil {
			return nil
		}
		if !os.IsExist(err) {
			return err
		}
		if fi, err := os.Stat(path); err == nil && fi.IsDir() && time.Since(fi.ModTime()) > stale {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is held by another process; try again (or delete it if nothing is running)", path)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// claudeLockPath matches proper-lockfile's realpath + ".lock".
func claudeLockPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p + ".lock"
}

// withStoreLock serialises changes to cc-swapper's own store.
func withStoreLock(fn func() error) error {
	p := filepath.Join(home(), ".cc-swapper.lock")
	if err := lock(p, time.Minute); err != nil {
		return err
	}
	defer os.Remove(p)
	return fn()
}

// withLocks also holds Claude Code's credential and config locks, so a running session
// can't write its refreshed token back halfway through a swap.
// shortcut: skips the newer ~/.claude/.oauth_refresh.lock (its format isn't a plain mkdir lock);
// Claude Code 2.1.326 still takes the legacy ~/.claude.lock during refresh. Revisit if that changes.
func withLocks(fn func() error) error {
	return withStoreLock(func() error {
		locks := []struct {
			path  string
			stale time.Duration
		}{
			{claudeLockPath(filepath.Join(home(), ".claude")), time.Minute},
			{claudeLockPath(claudeJSONPath()), 10 * time.Second},
		}
		for _, l := range locks {
			if err := lock(l.path, l.stale); err != nil {
				return err
			}
			defer os.Remove(l.path)
		}
		return fn()
	})
}
