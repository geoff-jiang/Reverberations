package analyze

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/build"
	"go/build/constraint"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
)

var (
	knownOS   = []string{"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows"}
	knownArch = []string{"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64", "ppc64le", "riscv64", "s390x", "wasm"}
)

// goBuildContext returns the build configuration the go command would use in
// dir: GOOS, GOARCH, CGO_ENABLED and -tags from GOFLAGS, as `go env` reports
// them (environment, `go env -w` file, and defaults).
// shortcut: GOEXPERIMENT and GOAMD64-style tool tags come from this binary's go/build, not from go env.
func goBuildContext(dir string) (build.Context, error) {
	cmd := exec.Command("go", "env", "-json", "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS")
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return build.Context{}, fmt.Errorf("go env: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	var e struct{ GOOS, GOARCH, CGO_ENABLED, GOFLAGS string }
	if err := json.Unmarshal(out.Bytes(), &e); err != nil {
		return build.Context{}, fmt.Errorf("go env: %v", err)
	}
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = e.GOOS, e.GOARCH, e.CGO_ENABLED == "1"
	ctx.BuildTags = nil
	for _, f := range strings.Fields(e.GOFLAGS) {
		if v, ok := strings.CutPrefix(f, "-tags="); ok { // the last -tags wins, as in the go command
			ctx.BuildTags = strings.FieldsFunc(v, func(r rune) bool { return r == ',' })
		}
	}
	return ctx, nil
}

// excludedReason explains why ctx does not build the Go file abs.
func excludedReason(ctx build.Context, abs string) string {
	dir, name := splitPath(abs)
	src, err := readCtx(ctx, abs)
	if err != nil {
		return "cannot be read: " + err.Error()
	}
	if !ctx.CgoEnabled {
		c := ctx
		c.CgoEnabled = true
		if ok, _ := c.MatchFile(dir, name); ok {
			return "excluded by the active build configuration: requires cgo; CGO_ENABLED=0 (the file imports \"C\")"
		}
	}
	oses, arches := map[string]bool{}, map[string]bool{}
	for _, o := range knownOS {
		for _, a := range knownArch {
			c := ctx
			c.GOOS, c.GOARCH = o, a
			if ok, _ := c.MatchFile(dir, name); ok {
				oses[o], arches[a] = true, true
			}
		}
	}
	switch {
	case len(oses) > 0 && len(arches) == len(knownArch) && len(oses) < len(knownOS):
		return "excluded by the active build configuration: GOOS-specific: " + only(oses, len(knownOS)) + "; the active GOOS is " + ctx.GOOS
	case len(arches) > 0 && len(oses) == len(knownOS) && len(arches) < len(knownArch):
		return "excluded by the active build configuration: GOARCH-specific: " + only(arches, len(knownArch)) + "; the active GOARCH is " + ctx.GOARCH
	case len(oses) > 0:
		return "excluded by the active build configuration: GOOS/GOARCH-specific: builds only for GOOS " + keys(oses) + " and GOARCH " + keys(arches) + "; the active pair is " + ctx.GOOS + "/" + ctx.GOARCH
	}
	if expr := buildConstraint(src); expr != "" {
		return "excluded by the active build configuration: build tags not satisfied (" + expr + "; active tags: " + activeTags(ctx) + ")"
	}
	return "excluded by the active build configuration"
}

func splitPath(abs string) (dir, name string) {
	i := strings.LastIndexAny(abs, `/\`)
	return abs[:i], abs[i+1:]
}

func keys(m map[string]bool) string {
	var s []string
	for k := range m {
		s = append(s, k)
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}

func activeTags(ctx build.Context) string {
	t := append([]string{ctx.GOOS, ctx.GOARCH}, ctx.BuildTags...)
	if ctx.CgoEnabled {
		t = append(t, "cgo")
	}
	return strings.Join(t, ",")
}

// readCtx reads a file the way ctx does, so that a deleted file can be read from the base commit.
func readCtx(ctx build.Context, abs string) ([]byte, error) {
	if ctx.OpenFile == nil {
		return os.ReadFile(abs)
	}
	rc, err := ctx.OpenFile(abs)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// buildConstraint returns the //go:build (or // +build) line of a file's source, if any.
func buildConstraint(src []byte) string {
	for _, l := range strings.Split(string(src), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if constraint.IsGoBuild(l) || constraint.IsPlusBuild(l) {
			return l
		}
		if !strings.HasPrefix(l, "//") {
			return ""
		}
	}
	return ""
}

// only phrases a set of platform names that is a strict subset of all of them.
func only(set map[string]bool, all int) string {
	if len(set) <= all/2 {
		return "builds only for " + keys(set)
	}
	return "does not build for the active platform; builds for " + keys(set)
}
