package analyze

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

func TestSnapshotKeepsSymlinksAndExecutableBitsAndRemovesItself(t *testing.T) {
	r := testrepo.New(t)
	r.Write("a/run.sh", "#!/bin/sh\n")
	r.Write("a/plain.txt", "x")
	if err := os.Chmod(filepath.Join(r.Dir, "a/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("plain.txt", filepath.Join(r.Dir, "a/link")); err != nil {
		t.Fatal(err)
	}
	r.Commit("c1")
	sha := strings.TrimSpace(r.Git("rev-parse", "HEAD"))
	s, err := git{dir: r.Dir}.snapshot(sha)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(s.dir, "a/run.sh")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("run.sh: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(s.dir, "a/plain.txt")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("plain.txt: %v %v", fi, err)
	}
	if to, err := os.Readlink(filepath.Join(s.dir, "a/link")); err != nil || to != "plain.txt" {
		t.Errorf("link: %q %v", to, err)
	}
	s.cleanup()
	if _, err := os.Stat(s.dir); err == nil {
		t.Error("snapshot not removed")
	}
}
