// Package sandbox runs go commands in a throwaway Docker container, for code
// that should not run directly on this machine.
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/proc"
)

const (
	maxCPUs = 4
	memory  = "6g"
	// grace is how long a container outlives the time limit of its tests when
	// nobody is left to remove it, because this program was killed.
	grace = 5 * time.Minute
)

// Lockdown are the docker run flags that keep the code in a container from
// changing the machine or taking all of it. What it may see and write is up to
// the mounts the caller adds.
func Lockdown(user, cpus, memory string) []string {
	return []string{"--user", user, "--cpus", cpus, "--memory", memory, "--memory-swap", memory, "--pids-limit", "4096",
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
}

// Choice is what the user asked for. The zero value is no sandbox.
type Choice struct {
	Docker bool
	Image  string // "" for the official image of the module's Go version
}

// Find returns the Docker to use for the module containing dir, nil when the
// user did not ask for one.
func (c Choice) Find(ctx context.Context, dir string) (*Docker, error) {
	if !c.Docker {
		return nil, nil
	}
	return find(ctx, dir, c.Image)
}

// Docker is a Docker that answers and has the image.
type Docker struct {
	Image string
	cpus  int
	env   goEnv
}

// goEnv is what the go command on this machine says about the module; the
// container must build the same thing.
type goEnv struct{ GOVERSION, GOMODCACHE, GOWORK, GOFLAGS, CGO_ENABLED, GOEXPERIMENT, GOARCH, GOHOSTARCH string }

// find checks that Docker answers and has the image. It downloads nothing:
// which image runs is the user's choice.
func find(ctx context.Context, dir, image string) (*Docker, error) {
	d := &Docker{Image: image}
	cmd := exec.CommandContext(ctx, "go", "env", "-json", "GOVERSION", "GOMODCACHE", "GOWORK", "GOFLAGS", "CGO_ENABLED", "GOEXPERIMENT", "GOARCH", "GOHOSTARCH")
	cmd.Dir = dir
	out, err := output(cmd)
	if err == nil {
		err = json.Unmarshal([]byte(out), &d.env)
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: asking go for the settings of the module: %w", err)
	}
	if d.Image == "" {
		if !version.IsValid(d.env.GOVERSION) {
			return nil, fmt.Errorf("sandbox: there is no official image for Go version %q, so name one with --image", d.env.GOVERSION)
		}
		d.Image = "golang:" + strings.TrimPrefix(d.env.GOVERSION, "go")
	}
	if strings.HasPrefix(d.Image, "-") {
		return nil, fmt.Errorf("sandbox: %q is not the name of an image", d.Image)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, errors.New("sandbox: Docker is not installed: there is no docker command on PATH")
	}
	cpus, err := output(exec.CommandContext(ctx, "docker", "info", "--format", "{{.NCPU}}"))
	if err == nil {
		d.cpus, err = strconv.Atoi(cpus)
	}
	if err != nil || d.cpus < 1 {
		return nil, fmt.Errorf("sandbox: Docker does not answer, is it running? (%v)", err)
	}
	d.cpus = min(d.cpus, maxCPUs)
	if _, err := output(exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", d.Image)); err != nil {
		return nil, fmt.Errorf("sandbox: cannot use the image %s: get it with `docker pull %s`, or name one you have with --image (%v)", d.Image, d.Image, err)
	}
	return d, nil
}

// Box is a running container.
type Box struct{ name, image string }

// Start starts a container for go commands in dir, a directory of the checkout
// at root, that need the packages pkgs. The checkout and the module cache are
// at the same paths as here, both read-only; only /tmp can be written, and it
// is removed with the container. limit is how long the commands may take.
func (d *Docker) Start(ctx context.Context, root, dir string, pkgs []string, limit time.Duration) (*Box, error) {
	if filepath.IsAbs(d.env.GOWORK) { // not "" or "off"
		// root has no symlinks. If the file itself is one it stays one, because
		// go reads what it lists relative to the link.
		target, _ := filepath.EvalSymlinks(d.env.GOWORK)
		if parent, err := filepath.EvalSymlinks(filepath.Dir(d.env.GOWORK)); err == nil {
			d.env.GOWORK = filepath.Join(parent, filepath.Base(d.env.GOWORK))
		}
		if in := root + string(filepath.Separator); !strings.HasPrefix(d.env.GOWORK, in) || !strings.HasPrefix(target, in) {
			return nil, fmt.Errorf("sandbox: the module uses the workspace file %s, which is or points outside the repository and cannot be seen in the container", d.env.GOWORK)
		}
	}
	b := &Box{name: fmt.Sprintf("reverberations-%d-%s", os.Getpid(), strings.ToLower(rand.Text()[:10])), image: d.Image}
	user := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	if os.Getuid() == 0 {
		user = "65534:65534" // nobody
	}
	args := slices.Concat([]string{"run", "--detach", "--rm", "--init", "--pull", "never", "--name", b.name, "--network", "none"},
		Lockdown(user, strconv.Itoa(d.cpus), memory),
		// A volume is as large as the disk allows and takes over the image's
		// permissions for /tmp, so that any user can write there.
		[]string{"--mount", "type=volume,target=/tmp", "--mount", readOnly(root),
			"--env", "HOME=/tmp", "--env", "GOPATH=/tmp/go", "--env", "GOCACHE=/tmp/go-build",
			"--env", "GOTOOLCHAIN=local", "--env", "GOPROXY=off",
			"--env", "GOFLAGS=" + d.env.GOFLAGS, "--env", "GOEXPERIMENT=" + d.env.GOEXPERIMENT})
	if d.env.CGO_ENABLED == "0" { // otherwise go turns it on if it finds a C compiler, see check
		args = append(args, "--env", "CGO_ENABLED=0")
	}
	if d.env.GOARCH != d.env.GOHOSTARCH {
		args = append(args, "--env", "GOARCH="+d.env.GOARCH)
	}
	if d.env.GOWORK != "" {
		args = append(args, "--env", "GOWORK="+d.env.GOWORK)
	}
	if _, err := os.Stat(d.env.GOMODCACHE); err == nil {
		args = append(args, "--mount", readOnly(d.env.GOMODCACHE), "--env", "GOMODCACHE="+d.env.GOMODCACHE)
	}
	args = append(args, "--entrypoint", "sleep", d.Image, strconv.Itoa(int((limit+grace)/time.Second)))
	if err := b.start(args); err != nil {
		return nil, fmt.Errorf("sandbox: the container did not start: %w", err)
	}
	if err := b.check(ctx, dir, pkgs, d.env.CGO_ENABLED == "1"); err != nil {
		b.Remove()
		return nil, err
	}
	return b, nil
}

// readOnly is the --mount value that shows path at the same place in the container.
func readOnly(path string) string {
	var s strings.Builder
	w := csv.NewWriter(&s) // a comma in the path must not become another option
	w.Write([]string{"type=bind", "source=" + path, "target=" + path, "readonly"})
	w.Flush()
	return strings.TrimSuffix(s.String(), "\n")
}

// check makes sure that go finds everything the packages need in the
// container, a C compiler (cgo) included. Without it a missing dependency would
// look like a broken package.
func (b *Box) check(ctx context.Context, dir string, pkgs []string, cgo bool) error {
	if cgo {
		in := b.Command(dir, []string{"go", "env", "CGO_ENABLED"})
		if on, err := output(exec.CommandContext(ctx, in[0], in[1:]...)); err == nil && on == "0" {
			return fmt.Errorf("sandbox: this machine builds with cgo, but the image %s has no C compiler: use an image with one, or set CGO_ENABLED=0 to plan and test without cgo", b.image)
		}
	}
	list := append([]string{"go", "list", "-deps", "-test"}, pkgs...)
	in := b.Command(dir, list)
	_, err := output(exec.CommandContext(ctx, in[0], in[1:]...))
	var ee *exec.ExitError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &ee) && ee.ExitCode() >= 125:
		return fmt.Errorf("sandbox: the image %s cannot run go: %w", b.image, err)
	}
	// If go cannot load them here either, the module itself is at fault: go
	// on, and go test will say how.
	here := exec.CommandContext(ctx, list[0], list[1:]...)
	here.Dir = dir
	if _, e := output(here); e != nil {
		return ctx.Err()
	}
	return fmt.Errorf("sandbox: go finds what the tests need on this machine but not in the container, which has only the repository, the module cache and the Go version of %s: %w", b.image, err)
}

// Command is argv as a command that runs in the container, in directory dir.
func (b *Box) Command(dir string, argv []string) []string {
	return append([]string{"docker", "exec", "--workdir", dir, b.name}, argv...)
}

// Problem returns an error when the sandbox itself can be behind the failure of
// a command in it, so that the failure says nothing about the tests.
func (b *Box) Problem() error {
	// The first file is of cgroup version 2, the second of version 1.
	in := b.Command("/", []string{"sh", "-c", "cat /sys/fs/cgroup/memory.events /sys/fs/cgroup/memory/memory.oom_control 2>/dev/null"})
	events, _ := exec.Command(in[0], in[1:]...).Output()
	for _, l := range strings.Split(string(events), "\n") {
		if n, ok := strings.CutPrefix(l, "oom_kill "); ok && n != "0" {
			return fmt.Errorf("sandbox: the tests used more memory than the container may have (%s), so a process was killed; with GOFLAGS=-p=1 in the environment the packages are tested one at a time", memory)
		}
	}
	if out, err := output(exec.Command("docker", "container", "inspect", "--format", "{{.State.Running}}", b.name)); err != nil || out != "true" {
		return fmt.Errorf("sandbox: the container stopped before the tests were done; it may have run out of memory (its limit is %s; with GOFLAGS=-p=1 in the environment the packages are tested one at a time)", memory)
	}
	return nil
}

// boxes are the containers that exist, so that RemoveAll can remove those that
// a deferred Remove will never reach.
var boxes = struct {
	sync.Mutex
	names   map[string]bool
	stopped bool
}{names: map[string]bool{}}

// start holds the lock until docker is done, so that RemoveAll cannot miss a
// container that is just being made.
func (b *Box) start(args []string) error {
	boxes.Lock()
	defer boxes.Unlock()
	if boxes.stopped {
		return errors.New("the program is stopping")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	proc.OwnGroup(cmd)
	boxes.names[b.name] = true
	_, err := output(cmd)
	if err != nil {
		remove(b.name) // it may exist without having started
	}
	return err
}

// Remove removes the container and everything written in it.
func (b *Box) Remove() {
	boxes.Lock()
	defer boxes.Unlock()
	remove(b.name)
}

// RemoveAll removes every container and lets no new one start. It is for a
// program that is about to exit.
func RemoveAll() {
	boxes.Lock()
	defer boxes.Unlock()
	boxes.stopped = true
	for _, name := range slices.Collect(maps.Keys(boxes.names)) {
		remove(name)
	}
}

func remove(name string) {
	if !boxes.names[name] {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "rm", "--force", "--volumes", name)
	proc.OwnGroup(cmd)
	cmd.Run() // if it fails, the container still ends by itself, see grace
	delete(boxes.names, name)
}

// output runs cmd and returns what it printed. An error has the end of what
// the command said about it.
func output(cmd *exec.Cmd) (string, error) {
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(errs.String())
		if len(said) > 1500 {
			said = "..." + strings.ToValidUTF8(said[len(said)-1500:], "")
		}
		if said == "" {
			return "", err
		}
		return "", fmt.Errorf("%w: %s", err, said)
	}
	return strings.TrimSpace(out.String()), nil
}
