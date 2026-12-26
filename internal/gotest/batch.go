package gotest

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// maxArgs is how many bytes of packages and names one go test command gets.
// Systems limit the length of a command; Windows has the lowest limit, 32 KB.
const maxArgs = 24_000

// batch is what one go test command runs.
type batch struct {
	jobs  []int           // indexes into the list of jobs
	whole bool            // every test of its packages; otherwise only names
	names map[string]bool // the tests to run, in whichever of its packages has them
	other map[string]bool // tests its packages have and the plan does not name there
	size  int
	alone bool // what a filter would pick in its package is unknown
}

// batches spreads the jobs over as few commands as it can: go test runs the
// packages of one command at the same time and compiles shared code once. A
// command has one -run filter for all its packages, so packages share it only
// if the filter picks no test that the plan does not name.
func batches(dir string, jobs []job) []batch {
	var bs []batch
next:
	for i, j := range jobs {
		b := batch{jobs: []int{i}, whole: j.whole, names: map[string]bool{}, other: map[string]bool{}, size: len(j.dir) + 3}
		if !j.whole {
			for _, n := range j.planned {
				b.names[n] = true
				b.size += len(n) + 1
			}
			has, err := testsIn(filepath.Join(dir, filepath.FromSlash(j.dir)))
			for _, n := range has {
				if !b.names[n] {
					b.other[n] = true
				}
			}
			b.alone = err != nil
		}
		for k := range bs {
			if a := &bs[k]; !a.alone && !b.alone && a.whole == b.whole && a.size+b.size <= maxArgs && !overlap(a.names, b.other) && !overlap(a.other, b.names) {
				a.join(b)
				continue next
			}
		}
		bs = append(bs, b)
	}
	return bs
}

func (a *batch) join(b batch) {
	a.jobs = append(a.jobs, b.jobs...)
	a.size += b.size
	for n := range b.names {
		a.names[n] = true
	}
	for n := range b.other {
		a.other[n] = true
	}
}

// args are the packages and the filter of the command. A batch of one runs the
// plan's own command.
func (a batch) args(jobs []job) []string {
	if len(a.jobs) == 1 {
		return jobs[a.jobs[0]].argv[2:]
	}
	var args, names []string
	for _, i := range a.jobs {
		args = append(args, pkgArg(jobs[i].dir))
	}
	if a.whole {
		return args
	}
	for n := range a.names {
		names = append(names, n)
	}
	slices.Sort(names)
	return append(args, "-run", "^("+strings.Join(names, "|")+")$")
}

func overlap(a, b map[string]bool) bool {
	for n := range a {
		if b[n] {
			return true
		}
	}
	return false
}

var testFunc = regexp.MustCompile(`(?m)^\s*func\s+((?:Test|Fuzz|Example)[^\s(\[]*)`)

// testsIn names the tests in the files of a package directory. It also finds
// those that the current build excludes or that are commented out, which only
// means that a package may get a command of its own without need.
func testsIn(dir string) ([]string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			return nil, err
		}
		for _, m := range testFunc.FindAllSubmatch(src, -1) {
			names = append(names, string(m[1]))
		}
	}
	return names, nil
}
