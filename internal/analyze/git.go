package analyze

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

type git struct {
	dir   string
	index string // private index copy, see withPrivateIndex
	base  string // commit the changes are measured from
	head  string // commit they are measured to; "" means the working tree
}

// withPrivateIndex returns g reading a temporary copy of the index. git diff
// refreshes the index file even with --no-optional-locks, and the user's own
// index must never change. The caller must call cleanup.
func (g git) withPrivateIndex() (_ git, cleanup func(), err error) {
	out, err := g.run("rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return g, nil, err
	}
	src := strings.TrimSuffix(string(out), "\n")
	dir, cleanup, err := tmpdir.Make("", "reverberations-index-")
	if err != nil {
		return g, nil, err
	}
	g.index = filepath.Join(dir, "index")
	b, err := os.ReadFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return g, cleanup, nil // no index: git treats the missing copy the same way
	}
	var st os.FileInfo
	if err == nil {
		st, err = os.Stat(src)
	}
	if err == nil {
		err = os.WriteFile(g.index, b, 0o600)
	}
	if err == nil {
		// git compares file times with the index's own time to spot racy edits.
		err = os.Chtimes(g.index, st.ModTime(), st.ModTime())
	}
	if err != nil {
		cleanup()
		return g, nil, fmt.Errorf("copying the git index: %w", err)
	}
	return g, cleanup, nil
}

// run executes git with literal pathspecs, so odd names are safe. It does not
// stop external diff drivers or textconv filters: a command that diffs must
// pass --no-ext-diff and --no-textconv itself, as changedFiles and hunks do.
func (g git) run(args ...string) ([]byte, error) {
	cmd := g.cmd(args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

func (g git) cmd(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"--no-pager", "--no-optional-locks", "--literal-pathspecs"}, args...)...)
	cmd.Dir = g.dir
	if g.index != "" {
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+g.index)
	}
	return cmd
}

// diffArgs are the revisions to diff: base alone compares with the working tree.
func (g git) diffArgs() []string {
	if g.head == "" {
		return []string{g.base}
	}
	return []string{g.base, g.head}
}

// changedFile is one path that differs between base and head.
type changedFile struct {
	path      string // slash path relative to the repository root
	status    byte   // A, M, D, T, ... from git; '?' for untracked
	untracked bool
}

func (g git) changedFiles() ([]changedFile, error) {
	var files []changedFile
	out, err := g.run(append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--name-status", "-z"}, append(g.diffArgs(), "--")...)...)
	if err != nil {
		return nil, err
	}
	toks := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; len(out) > 0 && i+1 < len(toks); i += 2 {
		files = append(files, changedFile{path: toks[i+1], status: toks[i][0]})
	}
	if g.head == "" { // untracked files belong to no commit
		if out, err = g.run("ls-files", "-z", "--others", "--exclude-standard"); err != nil {
			return nil, err
		}
		for _, p := range strings.Split(string(out), "\x00") {
			if p != "" {
				files = append(files, changedFile{path: p, status: '?', untracked: true})
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	return files, nil
}

type hunk struct{ oldStart, oldCount, newStart, newCount int }

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// hunks returns the zero-context hunks for one tracked file. Only the "@@"
// headers are read, so diff.noprefix, mnemonicprefix and color cannot matter.
func (g git) hunks(path string) ([]hunk, error) {
	out, err := g.run(append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--text", "-U0", "--inter-hunk-context=0"}, append(g.diffArgs(), "--", path)...)...)
	if err != nil {
		return nil, err
	}
	num := func(s string, def int) int {
		if s == "" {
			return def
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	var hs []hunk
	for _, line := range strings.Split(string(out), "\n") {
		if m := hunkHeader.FindStringSubmatch(line); m != nil {
			hs = append(hs, hunk{num(m[1], 1), num(m[2], 1), num(m[3], 1), num(m[4], 1)})
		}
	}
	return hs, nil
}

func (g git) baseBlob(path string) ([]byte, error) { return g.run("cat-file", "blob", g.base+":"+path) }
