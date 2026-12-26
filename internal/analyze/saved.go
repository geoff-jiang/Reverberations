package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// saved is the last plan of a directory, with everything it was made from. It
// is used again only while all of that is the same.
type saved struct {
	Base   string            // the revision as the user wrote it, which the plan shows
	Commit string            // what it was
	Files  map[string]string // see State
	Env    string            // see environment
	Read   []string          // the files the analysis read, those that Git ignores included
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
	if code := fingerprint(read, start); code != "" {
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

// environment is all that decides about a plan and is not in the code: this
// program, and the settings of the go command, which include its version and
// the module and workspace in use. It is "" when that cannot be known.
func environment(dir string) string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	cmd := exec.Command("go", "env", "-json")
	cmd.Dir = dir
	out, err := cmd.Output()
	var env map[string]string
	if err != nil || json.Unmarshal(out, &env) != nil {
		return ""
	}
	if f := env["GOFLAGS"]; strings.Contains(f, "-modfile") || strings.Contains(f, "-overlay") {
		return "" // they name files that are not looked at here
	}
	delete(env, "GOGCCFLAGS") // names a new temporary directory each time
	h := sha256.New()
	fmt.Fprintln(h, exe, st.Size(), st.ModTime().UnixNano(), os.Getenv("GOPACKAGESDRIVER"))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(h, "%s=%q\n", k, env[k])
	}
	if work := env["GOWORK"]; work != "" && work != "off" {
		for _, f := range []string{work, work + ".sum"} {
			if err := hashFile(h, f); err != nil {
				fmt.Fprintln(h, err)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fingerprint identifies the content of files, and which Go files and
// directories are beside them and above them in their module: a new file can
// belong to a package too. It is "" when one of them was written after a given
// time, because the analysis may then have read something else.
func fingerprint(files []string, before time.Time) string {
	h := sha256.New()
	roots, dirs := map[string]bool{}, map[string]bool{}
	late := func(name string) bool {
		st, err := os.Lstat(name)
		return !before.IsZero() && (err != nil || !st.ModTime().Before(before))
	}
	for _, f := range files {
		if late(f) {
			return ""
		}
		fmt.Fprintf(h, "%q\n", f)
		if err := hashFile(h, f); err != nil {
			fmt.Fprintln(h, err)
		}
		if filepath.Base(f) == "go.mod" {
			roots[filepath.Dir(f)] = true
			sum := filepath.Join(filepath.Dir(f), "go.sum")
			if err := hashFile(h, sum); err != nil {
				fmt.Fprintln(h, err)
			}
		}
	}
	for _, f := range files {
		for d := filepath.Dir(f); !dirs[d]; d = filepath.Dir(d) {
			dirs[d] = true
			if roots[d] {
				break
			}
		}
	}
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		if late(d) {
			return ""
		}
		entries, err := os.ReadDir(d)
		fmt.Fprintf(h, "%q %v\n", d, err)
		for _, e := range entries {
			if n := e.Name(); strings.HasSuffix(n, ".go") || e.IsDir() && n != "testdata" && !strings.HasPrefix(n, ".") && !strings.HasPrefix(n, "_") {
				fmt.Fprintf(h, "\t%q\n", n)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// keep is how long a plan stays on disk when no newer one replaces it.
const keep = 30 * 24 * time.Hour

// save replaces the saved plan in one step, so that a program that reads it at
// the same time sees the old one or the new one.
func save(file string, s saved) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "plan-*"))
	for _, f := range old {
		if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > keep {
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
