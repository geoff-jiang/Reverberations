package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// fakeDocker puts a docker command first on PATH that notes its arguments in
// the file calls and answers with the lines of a shell case statement.
func fakeDocker(t *testing.T, cases string) (env []string, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\ncase \"$*\" in\n" + cases + "\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}, calls
}

func TestDockerIsNeverStartedWithoutTheFlag(t *testing.T) {
	t.Parallel()
	r := readme(t)
	env, calls := fakeDocker(t, "")
	if res, _ := runWith(t, r, ".", env, "run"); res.Code != 4 {
		t.Errorf("exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
	if b, err := os.ReadFile(calls); err == nil {
		t.Errorf("docker was called: %s", b)
	}
	for _, args := range [][]string{{"run", "--sandbox="}, {"run", "--sandbox", "podman"}, {"run", "--image", "x"}, {"mcp", "--sandbox="}} {
		if res, _ := runWith(t, r, ".", env, args...); res.Code != 2 || res.Stdout != "" {
			t.Errorf("%v: exit %d, stdout %q", args, res.Code, res.Stdout)
		}
	}
}

// Whatever is wrong with the sandbox is an error of its own: exit code 1 and
// no report, so that nobody takes it for a failing test.
func TestSandboxProblemsAreNotTestFailures(t *testing.T) {
	t.Parallel()
	const works = "info*) echo 2;;\n'image inspect'*) echo id;;\nrun*) echo id;;\n"
	for _, c := range []struct{ name, docker, says string }{
		{"no Docker", "", "Docker is not installed"},
		{"Docker is not running", "*) echo 'Cannot connect to the Docker daemon' >&2; exit 1;;", "Docker does not answer, is it running?"},
		{"no image", "info*) echo 2;;\n*) echo 'No such image' >&2; exit 1;;", "docker pull golang:1."},
		{"no start", "info*) echo 2;;\nimage*) ;;\n*) echo 'bad mount' >&2; exit 125;;", "the container did not start"},
		{"no go in the image", works + "exec*) echo 'executable file not found' >&2; exit 127;;", "cannot run go"},
		{"no dependency", works + "exec*'go list'*) echo 'module lookup disabled by GOPROXY=off' >&2; exit 1;;", "GOPROXY=off"},
		{"no C compiler", works + "exec*'go env CGO_ENABLED'*) echo 0;;", "has no C compiler"},
		{"out of memory", works + "exec*'go test'*) exit 1;;\nexec*memory.events*) echo oom 3; echo oom_kill 1;;", "used more memory than the container may have"},
		{"the container dies", works + "exec*'go test'*) exit 137;;\ncontainer*) exit 1;;", "the container stopped"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := readme(t)
			var env []string
			var calls string
			if c.docker == "" { // only what the tool needs otherwise
				dir := t.TempDir()
				for _, name := range []string{"git", "go"} {
					p, err := exec.LookPath(name)
					if err == nil {
						err = os.Symlink(p, filepath.Join(dir, name))
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				env = []string{"PATH=" + dir}
			} else {
				env, calls = fakeDocker(t, c.docker)
			}
			env = append(env, "CGO_ENABLED=1") // whatever this machine has
			res, _ := runWith(t, r, ".", env, "run", "--sandbox", "docker")
			if res.Code != 1 || res.Stdout != "" || !strings.Contains(res.Stderr, c.says) {
				t.Errorf("exit %d, want 1 and %q\n%s%s", res.Code, c.says, res.Stdout, res.Stderr)
			}
			if b, _ := os.ReadFile(calls); strings.Contains(string(b), "\nrun ") && !strings.Contains(string(b), "\nrm --force --volumes reverberations-") {
				t.Errorf("the container was not removed:\n%s", b)
			}
		})
	}
}

// goImage is a Go image on this machine that can test a go 1.25 module. The
// tests that need one are skipped without it: go test ./... never needs Docker.
func goImage(t *testing.T) string {
	t.Helper()
	out, _ := exec.Command("docker", "image", "ls", "--format", "{{.Repository}}:{{.Tag}}", "golang").Output()
	for _, image := range strings.Fields(string(out)) {
		var minor int
		if _, err := fmt.Sscanf(image, "golang:1.%d", &minor); err == nil && minor >= 25 {
			return image
		}
	}
	t.Skip("no golang image of 1.25 or later: docker pull golang:1.27 to run this test")
	return ""
}

// The workspace file is found through the path the user is in, which can be a
// symlink, and the container sees the real one. The file can be a symlink too:
// go reads what it lists relative to the link. GOARCH must arrive there as well.
func TestSandboxSeesTheSameWorkspaceAndSettings(t *testing.T) {
	t.Parallel()
	image := goImage(t)
	r := testrepo.New(t)
	r.Write("conf/go.work", "go 1.25\n\nuse ./a\n")
	if err := os.Symlink("conf/go.work", filepath.Join(r.Dir, "go.work")); err != nil {
		t.Fatal(err)
	}
	r.Write("a/go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
	r.Write("a/a_test.go", "//go:build 386\n\npackage a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { A() }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc A() int { return 2 }\n")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.Dir, link); err != nil {
		t.Fatal(err)
	}
	cmd := r.Command([]string{"GOARCH=386", "PWD=" + filepath.Join(link, "a")}, "run", "--sandbox", "docker", "--image", image)
	cmd.Dir = filepath.Join(link, "a")
	if out, _ := cmd.CombinedOutput(); !strings.Contains(string(out), "Result: passed, 1 passed") {
		t.Errorf("%s", out)
	}
}

func TestSandboxGivesTheSameResult(t *testing.T) {
	t.Parallel()
	image := goImage(t)
	r := readme(t)
	before := r.Snapshot()
	report := func(args ...string) (rep gotest.Report) {
		cmd := r.Command(nil, append([]string{"run", "--json"}, args...)...)
		out, _ := cmd.Output()
		if err := json.Unmarshal(out, &rep); err != nil || cmd.ProcessState.ExitCode() != 4 {
			t.Fatalf("%v, %v\n%s", cmd.ProcessState, err, out)
		}
		if left := containers(t, cmd.Process.Pid); left != "" {
			t.Errorf("container left: %s", left)
		}
		return rep
	}
	direct, boxed := report(), report("--sandbox", "docker", "--image", image)
	if direct.Sandbox != "" || boxed.Sandbox != image {
		t.Errorf("sandbox %q and %q", direct.Sandbox, boxed.Sandbox)
	}
	boxed.Sandbox, boxed.DurationMS = direct.Sandbox, direct.DurationMS
	if !reflect.DeepEqual(direct, boxed) {
		t.Errorf("directly: %+v\nin the sandbox: %+v", direct, boxed)
	}
	if r.Snapshot() != before {
		t.Error("the checkout changed")
	}
}

// The module's own test tries to get out. It also uses a dependency, which has
// to come from the module cache of this machine.
func TestSandboxKeepsTheCodeIn(t *testing.T) {
	t.Parallel()
	image := goImage(t)
	proxy := testrepo.Proxy(t, "example.com/dep", "v1.0.0", map[string]string{"go.mod": "module example.com/dep\n\ngo 1.25\n", "dep.go": "package dep\n\nfunc One() int { return 1 }\n"})
	cache := t.TempDir()
	env := []string{"GOPROXY=" + proxy, "GOSUMDB=off", "GOFLAGS=-modcacherw", "GOMODCACHE=" + cache, "RV_TEST_SECRET=secret"}
	r := testrepo.New(t)
	r.Write("go.mod", goMod+"\nrequire example.com/dep v1.0.0\n")
	r.Write("a/a.go", "package a\n\nimport \"example.com/dep\"\n\nfunc A() int { return dep.One() }\n")
	r.Write("a/a_test.go", `package a

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestA(t *testing.T) {
	if A() != 2 {
		t.Error("wrong result")
	}
	for _, dir := range []string{".", "`+filepath.ToSlash(cache)+`", "/", "/usr/local/go"} {
		if err := os.WriteFile(filepath.Join(dir, "escaped"), nil, 0o644); err == nil {
			t.Errorf("wrote into %s", dir)
		}
	}
	if err := os.WriteFile(filepath.Join(t.TempDir(), "x"), nil, 0o644); err != nil {
		t.Error(err)
	}
	for _, addr := range []string{"1.1.1.1:443", "host.docker.internal:80"} {
		if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
			c.Close()
			t.Errorf("reached %s", addr)
		}
	}
	if os.Getuid() == 0 {
		t.Error("runs as root")
	}
	if os.Getenv("RV_TEST_SECRET") != "" {
		t.Error("sees the environment of the user")
	}
}
`)
	goIn(t, r.Dir, env, "mod", "tidy")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nimport \"example.com/dep\"\n\nfunc A() int { return dep.One() + 1 }\n")
	if res, _ := runWith(t, r, ".", env, "run", "--sandbox", "docker", "--image", image); res.Code != 0 || !strings.Contains(res.Stdout, "Result: passed, 1 passed") {
		t.Errorf("exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
}

// containers lists the containers a process started, running or not.
func containers(t *testing.T, pid int) string {
	t.Helper()
	out, err := exec.Command("docker", "ps", "--all", "--quiet", "--filter", fmt.Sprintf("name=^reverberations-%d-", pid)).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// inContainer waits until the endless test runs in the container of a process.
func inContainer(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if id := containers(t, pid); id != "" {
			if out, _ := exec.Command("docker", "top", id).Output(); strings.Contains(string(out), "a.test") {
				return
			}
		}
	}
	t.Fatal("the test never started in a container")
}

func TestInterruptingRemovesTheContainer(t *testing.T) {
	t.Parallel()
	image := goImage(t)
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
	r.Write("a/a_test.go", "package a\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestA(t *testing.T) {\n\tA()\n\ttime.Sleep(time.Hour)\n}\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc A() int { return 2 }\n")

	t.Run("terminal closes", func(t *testing.T) {
		t.Parallel()
		cmd := r.Command(nil, "run", "--sandbox", "docker", "--image", image)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer cmd.Process.Kill()
		inContainer(t, cmd.Process.Pid)
		cmd.Process.Signal(syscall.SIGHUP)
		cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 129 || out.Len() > 0 {
			t.Errorf("exit %d, stdout %q", code, out.String())
		}
		if left := containers(t, cmd.Process.Pid); left != "" {
			t.Errorf("container left: %s", left)
		}
	})
	t.Run("agent disconnects", func(t *testing.T) {
		t.Parallel()
		var server int
		disconnect(t, r, []string{"--sandbox", "docker", "--image", image}, "run_tests", func(_ string, pid int) {
			server = pid
			inContainer(t, pid)
		})
		if left := containers(t, server); left != "" {
			t.Errorf("container left: %s", left)
		}
	})
}
