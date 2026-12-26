package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// State is what Plan(dir, base, nil) looks at: the base commit, and the
// content of every file that differs from it. While it stays the same, so does
// the plan.
type State struct {
	base  string
	files map[string]string // path -> hash of the content
}

// Look returns the current state.
//
// shortcut: a changed submodule counts by name only, hash its own state when
// plans start to depend on what is inside one.
func Look(dir, base string) (*State, error) {
	root, _, err := repository(dir)
	if err != nil {
		return nil, err
	}
	g := git{dir: root}
	if g.base, err = g.commit(base); err != nil {
		return nil, err
	}
	g, cleanup, err := g.withPrivateIndex()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	files, err := g.changedFiles()
	if err != nil {
		return nil, err
	}
	s := &State{base: g.base, files: map[string]string{}}
	for _, f := range files {
		name := filepath.Join(root, filepath.FromSlash(f.path))
		if ownOutput(name) { // it is there, which the plan shows, and what is in it does not matter
			s.files[f.path] = "own output"
			continue
		}
		h := sha256.New()
		if err := hashFile(h, name); err != nil {
			fmt.Fprint(h, err) // deleted or unreadable: a state like any other
		}
		// Not the status, which staging a new file changes.
		s.files[f.path] = hex.EncodeToString(h.Sum(nil))
	}
	return s, nil
}

// changedTo names what is different now: files, and the base when it is another
// commit. It returns nil when nothing is.
func (s *State) changedTo(now *State) []string {
	var diff []string
	for _, sides := range [][2]*State{{s, now}, {now, s}} {
		for f, h := range sides[0].files {
			if sides[1].files[f] != h && !slices.Contains(diff, f) {
				diff = append(diff, f)
			}
		}
	}
	slices.Sort(diff)
	if s.base != now.base {
		diff = append([]string{"the base commit"}, diff...)
	}
	return diff
}

// Since returns a function that looks again and names what has changed.
func (s *State) Since(dir, base string) func() ([]string, error) {
	return func() ([]string, error) {
		now, err := Look(dir, base)
		if err != nil {
			return nil, err
		}
		return s.changedTo(now), nil
	}
}

// ownOutput reports whether name is the file that this program writes its output
// to, as with `run > out.txt`: that grows while the tests run.
func ownOutput(name string) bool {
	st, err := os.Lstat(name)
	if err != nil {
		return false
	}
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if out, err := f.Stat(); err == nil && os.SameFile(st, out) {
			return true
		}
	}
	return false
}

// hashFile writes what a file is and holds to h.
func hashFile(h io.Writer, name string) error {
	st, err := os.Lstat(name)
	if err != nil {
		return err
	}
	fmt.Fprintf(h, "%v %d\n", st.Mode(), st.Size())
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		to, err := os.Readlink(name)
		fmt.Fprintf(h, "%q\n", to)
		return err
	case st.Mode().IsRegular():
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(h, f)
		return err
	}
	return nil
}
