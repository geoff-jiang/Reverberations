package tmpdir

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// Cleanup comes while a directory is being filled, which must neither go on
// nor bring the directory back.
func TestCleanupDuringWrites(t *testing.T) {
	dir, remove, err := Make(t.TempDir(), "x-")
	if err != nil {
		t.Fatal(err)
	}
	filled, ended := make(chan bool), make(chan error)
	go func() {
		for i := 0; ; i++ {
			if i == 100 {
				close(filled)
			}
			if err := Write(func() error {
				p := filepath.Join(dir, strconv.Itoa(i%10), strconv.Itoa(i))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return err
				}
				return os.WriteFile(p, nil, 0o644)
			}); err != nil {
				ended <- err
				return
			}
		}
	}()
	<-filled
	Cleanup()
	if err := <-ended; err != errStopping {
		t.Errorf("the writer ended with %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the directory is still there: %v", err)
	}
	remove() // the deferred cleanup of the writer
	if _, _, err := Make("", "x-"); err != errStopping {
		t.Errorf("a directory was made after Cleanup: %v", err)
	}
}
