package analyze

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Every temporary directory is registered so that CleanupTemp, called from a
// signal handler, can remove what the deferred cleanups will never reach.
var tmp = struct {
	sync.Mutex
	dirs    map[string]bool
	stopped bool
}{dirs: map[string]bool{}}

// mkTemp creates a private directory (resolved through symlinks, so paths that
// tools print for it can be recognized) and returns the function that removes it.
func mkTemp(pattern string) (string, func(), error) {
	tmp.Lock()
	defer tmp.Unlock()
	if tmp.stopped {
		return "", nil, errors.New("the program is stopping")
	}
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	tmp.dirs[dir] = true
	return dir, func() {
		os.RemoveAll(dir)
		tmp.Lock()
		delete(tmp.dirs, dir)
		tmp.Unlock()
	}, nil
}

// CleanupTemp removes every temporary directory still registered and lets no
// new one be made. It is for a program that is about to exit.
func CleanupTemp() {
	tmp.Lock()
	defer tmp.Unlock()
	tmp.stopped = true
	for d := range tmp.dirs {
		os.RemoveAll(d)
	}
}
