package analyze

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

// snapshot is a commit's tree written to a temporary directory.
type snapshot struct {
	dir      string
	cleanup  func()
	gitlinks []string // submodule paths: only an empty place in the snapshot
}

// snapshot writes the tree of commit to a new temporary directory. The
// directory is resolved through symlinks, so it is the root go/packages sees.
//
// It copies the raw blobs itself instead of using git archive or
// checkout-index. Those apply export-ignore, export-subst, eol and ident
// conversion, and run user-configured smudge filters (arbitrary commands, and
// for LFS network downloads), so the analysis could see something other than
// the committed bytes that `git diff` numbers its lines against. Running
// configured filters from a read-only analysis is not acceptable. LFS files stay
// pointers, which is fine: no tracing depends on the content of non-Go files.
// Symlinks and the executable bit are kept; submodules cannot be exported.
func (g git) snapshot(commit string) (*snapshot, error) {
	out, err := g.run("ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	dir, cleanup, err := tmpdir.Make("", "reverberations-snapshot-")
	if err != nil {
		return nil, err
	}
	s := &snapshot{dir: dir, cleanup: cleanup}
	type entry struct{ mode, path string }
	var ents []entry
	var shas []string
	for _, rec := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(rec, "\t") // "<mode> <type> <sha>\t<path>"
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			continue
		}
		if f[1] == "commit" {
			s.gitlinks = append(s.gitlinks, p)
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			cleanup()
			return nil, fmt.Errorf("commit %s contains the unsafe path %q", commit, p)
		}
		ents, shas = append(ents, entry{f[0], p}), append(shas, f[2])
	}
	write := func(e entry, b []byte) error {
		dst := filepath.Join(dir, filepath.FromSlash(e.path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if e.mode == "120000" {
			return os.Symlink(string(b), dst)
		}
		perm := os.FileMode(0o644)
		if e.mode == "100755" {
			perm = 0o755
		}
		if err := os.WriteFile(dst, b, perm); err != nil {
			return err
		}
		return os.Chmod(dst, perm) // exact, whatever the umask
	}
	err = g.blobs(shas, func(i int, b []byte) error {
		return tmpdir.Write(func() error { return write(ents[i], b) })
	})
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("exporting commit %s: %w", commit, err)
	}
	return s, nil
}

// blobs streams the content of each object through one git process.
func (g git) blobs(shas []string, fn func(i int, content []byte) error) error {
	cmd := g.cmd("cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	pr, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		w := bufio.NewWriter(in)
		for _, s := range shas {
			w.WriteString(s + "\n")
		}
		w.Flush()
		in.Close()
	}()
	r := bufio.NewReader(pr)
	var rerr error
	for i := range shas {
		var header string
		if header, rerr = r.ReadString('\n'); rerr != nil {
			break
		}
		f := strings.Fields(header) // "<sha> blob <size>"
		if len(f) != 3 {
			rerr = fmt.Errorf("unexpected git cat-file answer %q", strings.TrimSpace(header))
			break
		}
		n, _ := strconv.Atoi(f[2])
		buf := make([]byte, n+1) // the content, then a newline
		if _, rerr = io.ReadFull(r, buf); rerr != nil {
			break
		}
		if rerr = fn(i, buf[:n]); rerr != nil {
			break
		}
	}
	if rerr != nil {
		cmd.Process.Kill()
	}
	werr := cmd.Wait()
	if rerr != nil {
		return rerr
	}
	if werr != nil {
		return fmt.Errorf("git cat-file: %v: %s", werr, strings.TrimSpace(errb.String()))
	}
	return nil
}
