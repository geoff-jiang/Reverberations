// Package tmpdir makes temporary directories that do not outlive the program,
// even when a signal ends it.
package tmpdir

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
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
		return "", nil, errStopping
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

var errStopping = errors.New("the program is stopping")

// Write runs f, which writes into a temporary directory, unless Cleanup has
// begun. A long series of writes needs it: Cleanup cannot remove a directory
// that is still being filled.
func Write(f func() error) error {
	tmp.Lock()
	defer tmp.Unlock()
	if tmp.stopped {
		return errStopping
	}
	return f()
}

// Cleanup removes every temporary directory still registered and lets no
// new one be made. It is for a program that is about to exit.
func Cleanup() {
	tmp.Lock()
	defer tmp.Unlock()
	tmp.stopped = true
	for d := range tmp.dirs {
		for range 50 { // a git or go command that is just ending may still add a file
			if os.RemoveAll(d) == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}
