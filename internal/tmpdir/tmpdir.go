// Package tmpdir makes temporary directories that do not outlive the program,
// even when a signal ends it.
package tmpdir

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Every directory is registered so that Cleanup, called from a signal handler,
// can remove what the deferred cleanups will never reach.
var tmp = struct {
	sync.Mutex
	dirs    map[string]bool
	stopped bool
}{dirs: map[string]bool{}}

// Make creates a private directory in parent ("" for the default place) and
// returns the function that removes it. The path is resolved through symlinks,
// so that it can be recognized in what tools print.
func Make(parent, pattern string) (string, func(), error) {
	tmp.Lock()
	defer tmp.Unlock()
	if tmp.stopped {
		return "", nil, errors.New("the program is stopping")
	}
	dir, err := os.MkdirTemp(parent, pattern)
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

// Cleanup removes every temporary directory still registered and lets no
// new one be made. It is for a program that is about to exit.
func Cleanup() {
	tmp.Lock()
	defer tmp.Unlock()
	tmp.stopped = true
	for d := range tmp.dirs {
		os.RemoveAll(d)
	}
}
