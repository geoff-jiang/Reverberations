package cli_test

import (
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// callbackRepo: pattern (changed) is reached through src, and a test reaches it
// only by way of code outside the module, or as testSrc says.
func callbackRepo(t *testing.T, src, testSrc string) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("mux.go", src)
	r.Write("pattern.go", "package shop\n\nfunc pattern() string { return \"/hubs/{id}\" }\n")
	r.Write("mux_test.go", testSrc)
	r.Commit("init")
	r.Write("pattern.go", "package shop\n\nfunc pattern() string { return \"/hubs/{id}x\" }\n")
	return r
}

const serveTest = `package shop

import (
	"net/http/httptest"
	"testing"
)

func TestServe(t *testing.T) {
	w := httptest.NewRecorder()
	New().ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Body.String() != "/hubs/{id}" {
		t.Fatal(w.Body.String())
	}
}
`

// outsideGaps returns the reasons of the outside_caller gaps, failing unless
// each is on file and the exit code says the plan has gaps.
func outsideGaps(t *testing.T, r *testrepo.Repo, file string) []string {
	t.Helper()
	p, res := full(t, r)
	var reasons []string
	for _, g := range p.Gaps {
		if g.Kind != "outside_caller" {
			t.Fatalf("unexpected gap %+v", g)
		}
		if g.File != file || g.Line == 0 {
			t.Fatalf("gap at %s:%d, want %s: %+v", g.File, g.Line, file, g)
		}
		reasons = append(reasons, g.Reason)
	}
	if want := map[bool]int{true: 3, false: 0}[len(reasons) > 0]; res.Code != want {
		t.Fatalf("exit %d with %d gap(s)", res.Code, len(reasons))
	}
	return reasons
}

// The case behind the misses of the evaluation (eval/results/chi-seed1-findings.md,
// finding 1): a method value handed to net/http. The test is not targeted, and
// the plan must say why instead of "no gaps".
func TestMethodValueGivenToALibraryIsAGap(t *testing.T) {
	t.Parallel()
	r := callbackRepo(t, `package shop

import "net/http"

type Mux struct{ handler http.Handler }

func New() *Mux {
	m := &Mux{}
	m.handler = http.HandlerFunc(m.route)
	return m
}

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.handler.ServeHTTP(w, r) }
func (m *Mux) route(w http.ResponseWriter, r *http.Request)     { w.Write([]byte(pattern())) }
`, serveTest)
	reasons := outsideGaps(t, r, "mux.go")
	if len(reasons) != 1 || !strings.Contains(reasons[0], "(*Mux).route reaches the change") || !strings.Contains(reasons[0], "(net/http)") {
		t.Fatalf("gaps %q", reasons)
	}
	if out := r.Run("plan").Stdout; !strings.Contains(out, "1 gap(s); this plan is incomplete") || !strings.Contains(out, "The broader tier covers them") {
		t.Fatalf("text:\n%s", out)
	}
}

// A function kept in a table and called through reflection has no caller in
// the call graph at all: the gap says its value is used.
func TestFunctionValueWithNoCallFoundIsAGap(t *testing.T) {
	t.Parallel()
	r := callbackRepo(t, `package shop

import (
	"strings"
	"text/template"
)

var funcs = template.FuncMap{"pattern": show}

func show() string { return pattern() }

func Render() string {
	var b strings.Builder
	template.Must(template.New("t").Funcs(funcs).Parse("{{pattern}}")).Execute(&b, nil)
	return b.String()
}
`, "package shop\n\nimport \"testing\"\n\nfunc TestRender(t *testing.T) {\n\tif Render() != \"/hubs/{id}\" {\n\t\tt.Fatal(Render())\n\t}\n}\n")
	reasons := outsideGaps(t, r, "mux.go")
	if len(reasons) != 1 || !strings.Contains(reasons[0], "shop.show reaches the change and is used as a value") {
		t.Fatalf("gaps %q", reasons)
	}
}

// Calls that lose nothing raise no gap: a closure is followed through the
// function around it, a callback given to module code is followed by the call
// graph, and what the testing package calls runs only when go test selects it.
func TestCallbacksThatAreFollowedAreNotGaps(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ src, test string }{
		"closure given to a library": {`package shop

import "sync"

var once sync.Once

func Load() (s string) {
	once.Do(func() { s = pattern() })
	return s
}
`, "func TestLoad(t *testing.T) { Load() }\n"},
		"callback given to module code": {`package shop

func apply(f func() string) string { return f() }

func show() string { return pattern() }

func Load() string { return apply(show) }
`, "func TestLoad(t *testing.T) { Load() }\n"},
		"subtest, benchmark and TestMain": {`package shop

func Load() string { return pattern() }
`, `func TestLoad(t *testing.T) {
	t.Run("sub", func(t *testing.T) { Load() })
	t.Cleanup(func() { Load() })
}

func BenchmarkLoad(b *testing.B) { Load() }

func TestMain(m *testing.M) {
	Load()
	m.Run()
}
`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := callbackRepo(t, c.src, "package shop\n\nimport \"testing\"\n\n"+c.test)
			if reasons := outsideGaps(t, r, "mux.go"); len(reasons) != 0 {
				t.Fatalf("gaps %q", reasons)
			}
			if out := r.Run("plan").Stdout; !strings.Contains(out, "-run '^(TestLoad)$'") {
				t.Fatalf("TestLoad not targeted:\n%s", out)
			}
		})
	}
}
