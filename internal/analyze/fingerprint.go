package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Fingerprint identifies what Plan(dir, base, nil) looks at: the base commit
// and the content of every file that differs from it. While two fingerprints
// are equal, a plan made at the first one is still the plan for the second.
//
// shortcut: a changed submodule counts by name only, hash its own state when
// plans start to depend on what is inside one.
func Fingerprint(dir, base string) (string, error) {
	root, _, err := repository(dir)
	if err != nil {
		return "", err
	}
	g := git{dir: root}
	if g.base, err = g.commit(base); err != nil {
		return "", err
	}
	g, cleanup, err := g.withPrivateIndex()
	if err != nil {
		return "", err
	}
	defer cleanup()
	files, err := g.changedFiles()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q %s\n", root, g.base)
	for _, f := range files {
		fmt.Fprintf(h, "%c %q ", f.status, f.path)
		if err := hashFile(h, filepath.Join(root, filepath.FromSlash(f.path))); err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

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
