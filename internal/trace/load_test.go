package trace

import (
	"os"
	"path/filepath"
	"testing"
)

// go/packages finds the go command through this process's environment, so
// loading one module must not leave its toolchain selected for the next one.
func TestUseModuleToolchainRestoresTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"GOROOT", "GOTOOLCHAIN"} {
		t.Setenv(k, "") // t.Setenv restores what the test leaves behind
		os.Unsetenv(k)  // an unset variable must come back unset
	}
	path := os.Getenv("PATH")
	reason, restore := useModuleToolchain(dir)
	if reason != "" {
		t.Fatalf("reason %q", reason)
	}
	if os.Getenv("GOTOOLCHAIN") != "local" || os.Getenv("GOROOT") == "" || os.Getenv("PATH") == path {
		t.Fatal("the module's toolchain was not selected")
	}
	restore()
	_, toolchain := os.LookupEnv("GOTOOLCHAIN")
	_, goroot := os.LookupEnv("GOROOT")
	if toolchain || goroot || os.Getenv("PATH") != path {
		t.Fatalf("not restored: GOTOOLCHAIN set %v, GOROOT set %v, PATH changed %v", toolchain, goroot, os.Getenv("PATH") != path)
	}
}
