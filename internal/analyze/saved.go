package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/modfile"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// saved is the last plan of a directory, with everything it was made from. It
// is used again only while all of that is the same.
type saved struct {
	Base   string            // the revision as the user wrote it, which the plan shows
	Commit string            // what it was
	Files  map[string]string // see State
	Env    string            // see environment
	Read   []string          // see trace.Result.Files
	Code   string            // their fingerprint, see fingerprint
	Plan   *plan.Plan
}

// Current returns the plan for the working tree: the last one, when nothing it
// was made from has changed since, and otherwise a new one. before is the state
// from which the plan was made.
func Current(dir, base string) (p *plan.Plan, before *State, reused bool, err error) {
	// Before the plan, so that an edit made meanwhile shows as a difference.
	if before, err = Look(dir, base); err != nil {
		return nil, nil, false, err
	}
	file, env := savedFile(dir), environment(dir)
	if file == "" || env == "" {
		p, err = Plan(dir, base, nil)
		return p, before, false, err
	}
	if b, err := os.ReadFile(file); err == nil {
		var s saved
		if json.Unmarshal(b, &s) == nil && s.Plan != nil && s.Base == base && s.Env == env &&
			len(before.changedTo(&State{base: s.Commit, files: s.Files})) == 0 && s.Code == fingerprint(s.Read, time.Time{}) {
			return s.Plan, before, true, nil
		}
	}
	start := time.Now().Add(-20 * time.Millisecond) // file systems keep time in steps of up to 10 ms
	p, read, err := makePlan(dir, base, nil)
	if err != nil || len(read) == 0 {
		return p, before, false, err
	}
	if code := fingerprint(read, start); code != "" && environment(dir) == env {
		// Saving is a convenience: without it the next plan takes longer.
		_ = save(file, saved{Base: base, Commit: before.base, Files: before.files, Env: env, Read: read, Code: code, Plan: p})
	}
	return p, before, false, nil
}

// savedFile is where the last plan for dir is kept, "" for nowhere.
func savedFile(dir string) string {
	root, prefix, err := repository(dir)
	where := os.Getenv("REVERBERATIONS_CACHE")
	if err != nil || where == "off" {
		return ""
	}
	if where == "" {
		user, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		where = filepath.Join(user, "reverberations")
	}
	id := sha256.Sum256([]byte(root + "\x00" + prefix))
	return filepath.Join(where, "plan-"+hex.EncodeToString(id[:16])+".json")
}

// program identifies this program, "" when that cannot be known. It is read at
// the start: an update can replace the file while a server runs.
var program = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	return fmt.Sprintln(exe, st.Size(), st.ModTime().UnixNano())
}()

// environment is all that decides about a plan and is not in the Go files: this
// program, the settings of the go command, which include its version, and the
// files that say which modules are in use. It is "" when that cannot be known.
func environment(dir string) string {
	cmd := exec.Command("go", "env", "-json")
	cmd.Dir = dir
	out, err := cmd.Output()
	var env map[string]string
	if program == "" || err != nil || json.Unmarshal(out, &env) != nil {
		return ""
	}
	if f := env["GOFLAGS"]; strings.Contains(f, "-modfile") || strings.Contains(f, "-overlay") {
		return "" // they name files that are not looked at here
	}
	files, err := moduleFiles(env["GOMOD"], env["GOWORK"])
	if err != nil {
		return ""
	}
	delete(env, "GOGCCFLAGS") // names a new temporary directory each time
	h := sha256.New()
	fmt.Fprintln(h, program, os.Getenv("GOPACKAGESDRIVER"))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(h, "%s=%q\n", k, env[k])
	}
	for _, f := range files {
		hashContent(h, f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// moduleFiles names every file that has a say in which version of which module
// is used, for the go.mod and go.work files that are in use. That includes
// go.mod files of modules from which no package is loaded. Some of the files
// need not exist.
func moduleFiles(mod, work string) ([]string, error) {
	var files []string
	mods := []string{mod}
	at := func(file, dir string) string { // the module file in a directory that file names
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(file), filepath.FromSlash(dir))
		}
		return filepath.Join(dir, "go.mod")
	}
	if work != "" && work != "off" {
		files = append(files, work, work+".sum", filepath.Join(filepath.Dir(work), "vendor", "modules.txt"))
		src, err := os.ReadFile(work)
		if err != nil {
			return nil, err
		}
		f, err := modfile.ParseWork(work, src, nil)
		if err != nil {
			return nil, err
		}
		for _, u := range f.Use {
			mods = append(mods, at(work, u.Path))
		}
		for _, r := range f.Replace {
			if r.New.Version == "" { // a directory
				files = append(files, at(work, r.New.Path))
			}
		}
	}
	for _, m := range mods {
		dir := filepath.Dir(m)
		files = append(files, m, filepath.Join(dir, "go.sum"), filepath.Join(dir, "vendor", "modules.txt"))
		src, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		f, err := modfile.Parse(m, src, nil)
		if err != nil {
			return nil, err
		}
		for _, r := range f.Replace {
			if r.New.Version == "" {
				files = append(files, at(m, r.New.Path))
			}
		}
	}
	return files, nil
}

// fingerprint identifies the Go code that a plan was made from: the files that
// were read, the Go files beside them, and all others in their modules, where a
// new or changed file can become part of a package. It is "" when one of them
// was written after a given time, because the analysis may then have read
// something else.
func fingerprint(read []string, before time.Time) string {
	files, dirs := map[string]bool{}, map[string]bool{}
	for _, f := range read {
		files[f], dirs[filepath.Dir(f)] = true, true
		if filepath.Base(f) == "go.mod" {
			root := filepath.Dir(f)
			if to, err := filepath.EvalSymlinks(root); err == nil {
				root = to // the walk does not follow a link
			}
			modules(root, files, dirs)
		}
	}
	for d := range dirs {
		entries, _ := os.ReadDir(d) // if that fails, so does reading the files in it
		for _, e := range entries {
			if n := e.Name(); strings.HasSuffix(n, ".go") && n[0] != '.' && n[0] != '_' || n == "go.mod" {
				files[filepath.Join(d, n)] = true
			}
		}
	}
	if !before.IsZero() {
		for _, names := range []map[string]bool{files, dirs} {
			for name := range names {
				for _, stat := range []func(string) (os.FileInfo, error){os.Lstat, os.Stat} { // a link and its target
					if st, err := stat(name); err != nil || !st.ModTime().Before(before) {
						return ""
					}
				}
			}
		}
	}
	h := sha256.New()
	for _, f := range slices.Sorted(maps.Keys(files)) {
		hashContent(h, f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// modules adds the directories of the module at root in which ./... looks for
// packages, and the go.mod files of the modules inside it.
func modules(root string, files, dirs map[string]bool) {
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			files[path] = true // that it cannot be read is all there is to know
			return fs.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		if n := d.Name(); path != root {
			if n == "vendor" || n == "testdata" || n[0] == '.' || n[0] == '_' {
				return fs.SkipDir
			}
			mod := filepath.Join(path, "go.mod")
			if st, err := os.Stat(mod); err == nil && !st.IsDir() {
				files[mod] = true
				return fs.SkipDir
			}
		}
		dirs[path] = true
		return nil
	})
}

// hashContent writes the content of a file to h, that of its target if it is a
// link, or why it cannot be read.
func hashContent(h io.Writer, name string) {
	b, err := os.ReadFile(name)
	fmt.Fprintf(h, "%q %d %v\n", name, len(b), err)
	h.Write(b)
}

// keep is how long a plan stays on disk when no newer one replaces it.
const keep = 30 * 24 * time.Hour

// planFile matches what save writes, the temporary file included. The user can
// choose the directory, so there may be other files in it.
var planFile = regexp.MustCompile(`^plan-[0-9a-f]{32}\.json(\.\d+)?$`)

// save replaces the saved plan in one step, so that a program that reads it at
// the same time sees the old one or the new one.
func save(file string, s saved) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "plan-*"))
	for _, f := range old {
		if st, err := os.Lstat(f); err == nil && planFile.MatchString(filepath.Base(f)) && time.Since(st.ModTime()) > keep {
			os.Remove(f)
		}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(file)+".*") // only its owner can read it
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
