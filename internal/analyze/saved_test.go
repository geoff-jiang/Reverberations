package analyze

import (
	"os"
	"path/filepath"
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
