package analyze

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A file that was written after the analysis began may not be what it read.
func TestFingerprintRefusesFilesWrittenMeanwhile(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for _, name := range []string{"a/a.go", "go.mod"} {
		f := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	at := func(when time.Time, names ...string) {
		for _, n := range names {
			if err := os.Chtimes(filepath.Join(dir, n), when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	start := time.Now()
	at(start.Add(-time.Hour), "a/a.go", "go.mod", "a", ".")
	old := fingerprint(files, start)
	if old == "" || old != fingerprint(files, time.Time{}) {
		t.Fatalf("fingerprint %q", old)
	}
	for _, name := range []string{"a/a.go", "a"} {
		at(start.Add(time.Second), name)
		if got := fingerprint(files, start); got != "" {
			t.Errorf("%s was written meanwhile, fingerprint %q", name, got)
		}
		at(start.Add(-time.Hour), name)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if got := fingerprint(files, time.Time{}); got == old || got == "" {
		t.Errorf("a file is gone, fingerprint %q", got)
	}
}

// A plan can be used again only if nothing that decides about it has changed,
// and that includes files that the analysis did not read.
func TestFingerprintSeesEveryChange(t *testing.T) {
	const mod = "module example.com/m\n\ngo 1.25\n"
	for name, c := range map[string]struct {
		before, change map[string]string // files to write; a value "-> x" is a link to x
		same           bool
	}{
		"nothing":                        {same: true},
		"a file that is not Go":          {change: map[string]string{"m/a/a.txt": "1"}, same: true},
		"a hidden Go file":               {change: map[string]string{"m/a/.#a.go": "-> nowhere"}, same: true},
		"an empty directory":             {change: map[string]string{"m/b/c/keep": ""}, same: true},
		"a file that was read":           {change: map[string]string{"m/a/a.go": "package a // 2"}},
		"a file beside it":               {change: map[string]string{"m/a/b.go": "package a"}},
		"the target of a link":           {before: map[string]string{"m/a/l.go": "-> ../../l.go", "l.go": "package a"}, change: map[string]string{"l.go": "package a // 2"}},
		"beside a vendored file":         {change: map[string]string{"m/vendor/x/y.go": "package x"}},
		"a module in testdata":           {change: map[string]string{"m/testdata/t/go.mod": mod}},
		"a new package":                  {change: map[string]string{"m/b/c/c.go": "package c"}},
		"a package not in this build":    {before: map[string]string{"m/b/b.go": "//go:build x\n\npackage b"}, change: map[string]string{"m/b/b.go": "package b"}},
		"a module inside":                {change: map[string]string{"m/a/go.mod": mod}},
		"a module inside it":             {before: map[string]string{"m/b/go.mod": mod}, change: map[string]string{"m/b/go.mod": mod + "// 2"}},
		"a module that is not used":      {before: map[string]string{"m/b/go.mod": mod}, change: map[string]string{"m/b/b.go": "package b"}, same: true},
		"beside a directory go.mod":      {before: map[string]string{"m/b/go.mod/keep": ""}, change: map[string]string{"m/b/b.go": "package b"}},
		"a file of a replacement":        {change: map[string]string{"v/v.go": "package v // 2"}},
		"a module in a replacement":      {change: map[string]string{"v/in/go.mod": mod}},
		"go.mod":                         {change: map[string]string{"m/go.mod": mod}},
		"go.sum":                         {change: map[string]string{"m/go.sum": "x"}},
		"the vendor directory":           {change: map[string]string{"m/vendor/modules.txt": "x"}},
		"an unused replacement":          {change: map[string]string{"unused/go.mod": mod + "// 2"}},
		"go.work":                        {change: map[string]string{"go.work": "go 1.25\n\nuse ./m\n"}},
		"go.work.sum":                    {change: map[string]string{"go.work.sum": "x"}},
		"another module of the work":     {change: map[string]string{"other/go.mod": mod + "// 2"}},
		"a replacement of the work":      {change: map[string]string{"forwork/go.mod": mod + "// 2"}},
		"the vendor directory of work":   {change: map[string]string{"vendor/modules.txt": "x"}},
		"a replacement of the other one": {change: map[string]string{"forother/go.mod": mod + "// 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			put := func(files map[string]string) {
				t.Helper()
				for f, text := range files {
					f = filepath.Join(dir, f)
					err := os.MkdirAll(filepath.Dir(f), 0o755)
					if to, link := strings.CutPrefix(text, "-> "); link && err == nil {
						err = os.Symlink(to, f)
					} else if err == nil {
						err = os.WriteFile(f, []byte(text), 0o644)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			replace := func(name, dir string) string {
				return "\nreplace example.com/" + name + " => " + dir + "\n"
			}
			put(map[string]string{
				"m/go.mod": mod + replace("v", "../link") + replace("unused", "../unused"), "m/a/a.go": "package a",
				"m/vendor/x/x.go": "package x", "m/testdata/t/t.go": "package t",
				"v/go.mod": mod, "v/v.go": "package v", "v/in/in.go": "package in", "link": "-> v",
				"unused/go.mod": mod, "forwork/go.mod": mod, "forother/go.mod": mod,
				"other/go.mod": mod + replace("forother", "../forother"),
				"go.work":      "go 1.25\n\nuse (\n\t./m\n\t./other\n)\n" + replace("forwork", "./forwork"),
			})
			put(c.before)
			read := []string{filepath.Join(dir, "m/go.mod"), filepath.Join(dir, "m/a/a.go"), filepath.Join(dir, "link/go.mod"), filepath.Join(dir, "link/v.go"),
				filepath.Join(dir, "m/vendor/x/x.go"), filepath.Join(dir, "m/testdata/t/t.go")}
			state := func() string {
				t.Helper()
				env, code := environment(filepath.Join(dir, "m")), fingerprint(read, time.Time{})
				if env == "" || code == "" {
					t.Fatalf("not known: %q %q", env, code)
				}
				return env + code
			}
			old := state()
			put(c.change)
			if same := state() == old; same != c.same {
				t.Errorf("same: %v", same)
			}
		})
	}
}
