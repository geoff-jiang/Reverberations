package analyze

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

// goEnv returns the environment entries every go command that runs in dir
// must get (through exec.Cmd.Env, or packages.Config.Env), so that none of
// them can write go.mod, go.sum, go.work or go.work.sum of the user:
//
//   - -mod=mod in GOFLAGS, wherever it comes from (the environment or
//     `go env -w`), becomes -mod=readonly: it lets go edit go.mod and go.sum.
//     Every other flag stays, -modfile, -modcacherw and -tags among them.
//     Nothing else is added: forcing -mod=readonly on everyone would override
//     the vendor directory a module uses by default, which a user who wrote
//     -mod=mod had already overridden.
//   - In workspace mode go writes the hashes it needs to go.work.sum whatever
//     -mod says, so the workspace is replaced by a private copy of go.work and
//     go.work.sum with absolute paths. Those copies are removed by cleanup.
//
// shortcut: hashes go adds to the private go.work.sum are lost, so the next run fetches them again, when that is too slow keep a cache outside the repository.
func goEnv(dir string) (env []string, cleanup func(), err error) {
	cmd := exec.Command("go", "env", "-json", "GOFLAGS", "GOWORK") // reads only: it never writes
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, nil, fmt.Errorf("go env: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	var e struct{ GOFLAGS, GOWORK string }
	if err := json.Unmarshal(out.Bytes(), &e); err != nil {
		return nil, nil, fmt.Errorf("go env: %v", err)
	}
	cleanup = func() {}
	if flags := readOnlyFlags(e.GOFLAGS); flags != e.GOFLAGS {
		env = append(env, "GOFLAGS="+flags)
	}
	if e.GOWORK == "" || e.GOWORK == "off" {
		return env, cleanup, nil
	}
	work, cleanup, err := privateWork(e.GOWORK)
	if err != nil {
		return nil, nil, err
	}
	return append(env, "GOWORK="+work), cleanup, nil
}

// readOnlyFlags replaces -mod=mod in a GOFLAGS value with -mod=readonly. The
// go command splits it at spaces that are not escaped with a backslash, and a
// flag may have one or two dashes. (-mod=readonly rather than no flag at all:
// go/packages asks go a question with modules off, and go rejects -modfile
// there unless some -mod flag is present.)
func readOnlyFlags(goflags string) string {
	var keep []string
	var tok strings.Builder
	flush := func() {
		if t := tok.String(); t == "-mod=mod" || t == "--mod=mod" {
			keep = append(keep, "-mod=readonly")
		} else if t != "" {
			keep = append(keep, t)
		}
		tok.Reset()
	}
	for i := 0; i < len(goflags); i++ {
		switch c := goflags[i]; {
		case c == '\\' && i+1 < len(goflags):
			tok.WriteByte(c)
			i++
			tok.WriteByte(goflags[i])
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			flush()
		default:
			tok.WriteByte(c)
		}
	}
	flush()
	return strings.Join(keep, " ")
}

// privateWork copies the go.work file and its go.work.sum to a temporary
// directory, with every directory it names made absolute, and returns the
// copy's path.
func privateWork(work string) (string, func(), error) {
	src, err := os.ReadFile(work)
	if err != nil {
		return "", nil, fmt.Errorf("reading go.work: %v", err)
	}
	wf, err := modfile.ParseWork("go.work", src, nil) // the name only appears in errors, and the repository's path is not for the output
	if err != nil {
		return "", nil, err
	}
	base := filepath.Dir(work)
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(base, filepath.FromSlash(p))
	}
	for _, u := range wf.Use { // in place: SetUse lists a path twice that is absolute already
		words := u.Syntax.Token
		words[len(words)-1] = modfile.AutoQuote(abs(u.Path))
	}
	for _, r := range append([]*modfile.Replace(nil), wf.Replace...) {
		if r.New.Version == "" { // a directory
			if err := wf.AddReplace(r.Old.Path, r.Old.Version, abs(r.New.Path), ""); err != nil {
				return "", nil, err
			}
		}
	}
	dir, cleanup, err := tmpdir.Make("", "reverberations-gowork-")
	if err != nil {
		return "", nil, err
	}
	wf.Cleanup()
	err = os.WriteFile(filepath.Join(dir, "go.work"), modfile.Format(wf.Syntax), 0o600)
	if sum, serr := os.ReadFile(work + ".sum"); err == nil && serr == nil {
		err = os.WriteFile(filepath.Join(dir, "go.work.sum"), sum, 0o600)
	}
	if v := filepath.Join(base, "vendor"); err == nil { // a workspace vendor directory is found next to go.work
		if _, serr := os.Stat(v); serr == nil {
			err = os.Symlink(v, filepath.Join(dir, "vendor"))
		}
	}
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("copying go.work: %v", err)
	}
	return filepath.Join(dir, "go.work"), cleanup, nil
}
