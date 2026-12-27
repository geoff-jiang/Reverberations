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

// outsideNotes returns the reasons of the outside_caller notes, failing unless
// each is on file. A note is not a gap: the plan stays complete and exits 0.
func outsideNotes(t *testing.T, r *testrepo.Repo, file string) []string {
	t.Helper()
	p, res := full(t, r)
	var reasons []string
	for _, g := range p.Notes {
		if g.Kind != "outside_caller" || g.File != file || g.Line == 0 {
			t.Fatalf("note %+v, want an outside_caller in %s", g, file)
		}
		reasons = append(reasons, g.Reason)
	}
	if res.Code != 0 || len(p.Gaps) != 0 {
		t.Fatalf("exit %d, gaps %+v", res.Code, p.Gaps)
	}
	return reasons
}

// Code that only a library runs is followed from whoever gives it to the
// library. All of these reach pattern, and none of them calls it in a way that
// can be seen in the module.
func TestCodeGivenToALibraryIsFollowed(t *testing.T) {
	t.Parallel()
	const render = "package shop\n\nimport \"testing\"\n\nfunc TestRender(t *testing.T) { Render() }\n\nfunc TestOther(t *testing.T) { Other() }\n"
	for name, c := range map[string]struct{ src, test, path string }{
		// The misses of the evaluation (eval/results/chi-seed1-findings.md, finding 1).
		"method value": {`package shop

import "net/http"

type Mux struct{ handler http.Handler }

func New() *Mux {
	m := &Mux{}
	m.handler = http.HandlerFunc(m.route)
	return m
}

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.handler.ServeHTTP(w, r) }
func (m *Mux) route(w http.ResponseWriter, r *http.Request)     { w.Write([]byte(pattern())) }
`, serveTest, "TestServe>New>route>pattern"},
		"function in a table": {`package shop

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

func Other() {}
`, render, "TestRender>Render>funcs>show>pattern"},
		// encoding/json makes the Item itself, by reflection.
		"method of a type inside the value": {`package shop

import "encoding/json"

type Item struct{ name string }

func (i *Item) UnmarshalJSON([]byte) error { i.name = pattern(); return nil }

type Cart struct{ Items map[string][]*Item }

func Render() {
	var c Cart
	json.Unmarshal([]byte(` + "`{\"Items\":{\"a\":[1]}}`" + `), &c)
}

func Other() { json.Unmarshal([]byte("1"), new(int)) }
`, render, "TestRender>Render>UnmarshalJSON>pattern"},
		// The library gets the type and never a value of it.
		"method of a type argument": {`package shop

import "example.com/lib"

type Item struct{}

func (Item) Name() string { return pattern() }

func Render() string { return lib.Zero[Item]() }

func Other() string { return lib.Zero[lib.Plain]() }
`, render, "TestRender>Render>Name>pattern"},
		"method of a type argument of a library type": {`package shop

import "example.com/lib"

type Item struct{}

func (Item) Name() string { return pattern() }

func Render() string { var b lib.Box[Item]; return b.Name() }

func Other() string { var b lib.Box[lib.Plain]; return b.Name() }
`, render, "TestRender>Render>Name>pattern"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := callbackRepo(t, c.src, c.test)
			if strings.Contains(c.src, "example.com/lib") {
				r.Write("lib/go.mod", "module example.com/lib\n\ngo 1.25\n")
				r.Write("lib/lib.go", `package lib

type Named interface{ Name() string }

type Plain struct{}

func (Plain) Name() string { return "" }

func Zero[T Named]() string { var t T; return t.Name() }

type Box[T Named] struct{ v T }

func (b *Box[T]) Name() string { return b.v.Name() }
`)
				r.Write("go.mod", goMod+"\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ./lib\n")
				r.Git("add", "lib", "go.mod")
				r.Git("commit", "-q", "-m", "lib")
			}
			p, res := delOf(t, r)
			if len(p.Targeted.Tests) != 1 || pathOf(p.Targeted.Tests[0].Path) != c.path {
				t.Fatalf("exit %d, want only %s:\n%s", res.Code, c.path, r.Run("plan").Stdout)
			}
			if reasons := outsideNotes(t, r, "mux.go"); len(reasons) != 0 {
				t.Fatalf("notes %q", reasons)
			}
		})
	}
}

// A decoder inside the module that works by reflection, as go-ethereum's rlp:
// the only call of DecodeRLP is on a value that reflection made.
func TestMethodCalledByReflectionInTheModuleIsFollowed(t *testing.T) {
	t.Parallel()
	r := callbackRepo(t, `package shop

import "reflect"

type Decoder interface{ DecodeRLP() }

type Header struct{ n int }

func (h *Header) DecodeRLP() { pattern() }

type Block struct{ Header Header }

func Decode(v any) {
	f := reflect.ValueOf(v).Elem()
	for i := 0; i < f.NumField(); i++ {
		if d, ok := f.Field(i).Addr().Interface().(Decoder); ok {
			d.DecodeRLP()
		}
	}
}
`, `package shop

import "testing"

func TestBlock(t *testing.T) { Decode(new(Block)) }

func TestOther(t *testing.T) { Decode(new(struct{ N int })) }
`)
	p, res := delOf(t, r)
	if len(p.Targeted.Tests) != 1 || pathOf(p.Targeted.Tests[0].Path) != "TestBlock>Decode>DecodeRLP>pattern" {
		t.Fatalf("exit %d, want only TestBlock:\n%s", res.Code, r.Run("plan").Stdout)
	}
}

// A suite whose methods the module itself finds by reflection, as restic's
// tests of its backends. The methods of other types are not tied to it.
func TestMethodFoundByReflectionInTheModuleIsFollowed(t *testing.T) {
	t.Parallel()
	r := callbackRepo(t, `package shop

import "reflect"

type Suite[C any] struct{ config C }

func (s *Suite[C]) CheckPattern() { pattern() }

func (s *Suite[C]) Run() {
	v := reflect.ValueOf(s)
	for i := range v.NumMethod() {
		v.Method(i).Interface().(func())()
	}
}
`, `package shop

import "testing"

func TestSuite(t *testing.T) { (&Suite[int]{}).Run() }

func TestMade(t *testing.T) { var v any = &Suite[int]{}; _ = v }
`)
	p, res := delOf(t, r)
	if len(p.Targeted.Tests) != 1 || pathOf(p.Targeted.Tests[0].Path) != "TestSuite>Run>CheckPattern>pattern" {
		t.Fatalf("exit %d, want only TestSuite:\n%s", res.Code, r.Run("plan").Stdout)
	}
}

// A function that init only registers does not run then, so what it would
// change says nothing about init. That holds through wrappers, as in Caddy's
// commands, and ends where something on the way calls the function.
func TestRegisteredFunctionsDoNotRunAtTheStart(t *testing.T) {
	t.Parallel()
	const src = `package shop

var count = map[string]int{}

var commands = map[string]func() error{}

func bump() { count["bump"]++ }

func show() { pattern() }

func wrap(f func()) func() error { return func() error { f(); return nil } }

func Register(name string, f func()) {
	run := wrap(f)
	commands[name] = run
}

func init() {
	Register("bump", bump)
	Register("show", show)
}
`
	const uses = "package shop\n\nimport \"testing\"\n\nfunc TestCount(t *testing.T) { _ = count[\"bump\"] }\n\nfunc TestCommand(t *testing.T) { commands[\"show\"]() }\n"
	for name, c := range map[string]struct {
		src  string
		want int
	}{
		"only registered":       {src, 1},
		"run while registering": {strings.Replace(src, "commands[name] = run\n", "commands[name] = run\n\trun()\n", 1), 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := callbackRepo(t, c.src, uses)
			p, res := delOf(t, r)
			if len(p.Targeted.Tests) != c.want || !strings.Contains(res.Stdout, "TestCommand") {
				t.Fatalf("want %d tests:\n%s", c.want, r.Run("plan").Stdout)
			}
		})
	}
}

// Setup functions that are kept somewhere first and called from there while the
// package starts do run then.
func TestKeptFunctionsThatRunAtTheStartAreFollowed(t *testing.T) {
	t.Parallel()
	const main = "\nfunc TestMain(m *testing.M) { runAll(); os.Exit(m.Run()) }\n"
	for name, c := range map[string]struct{ src, main string }{
		"variable":       {"var setup = add\n\nfunc init() { setup() }\n", ""},
		"slice":          {"var setups = []func(){add}\n\nfunc init() { for _, f := range setups { f() } }\n", ""},
		"local map":      {"func init() { for _, f := range map[string]func(){\"a\": add} { f() } }\n", ""},
		"field":          {"type step struct{ f func() }\n\nfunc init() { s := step{f: add}; s.f() }\n", ""},
		"variadic":       {"func all(fs ...func()) { for _, f := range fs { f() } }\n\nfunc init() { all(add) }\n", ""},
		"wrapped":        {"func wrap(f func()) func() error { return func() error { f(); return nil } }\n\nvar setups = []func() error{wrap(add)}\n\nfunc init() { setups[0]() }\n", ""},
		"other init":     {"var setups []func()\n\nfunc init() { setups = append(setups, add) }\n\nfunc init() { for _, f := range setups { f() } }\n", ""},
		"run by library": {"var setups = []func(){add}\n\nvar once sync.Once\n\nfunc init() { once.Do(setups[0]) }\n", ""},
		"TestMain":       {"var setups []func()\n\nfunc init() { setups = append(setups, add) }\n\nfunc runAll() { for _, f := range setups { f() } }\n", main},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			imports := ""
			if strings.Contains(c.src, "sync.") {
				imports = "import \"sync\"\n\n"
			}
			src := "package shop\n\n" + imports + "type Shower interface{ Show() string }\n\ntype hub struct{}\n\nfunc (hub) Show() string { return pattern() }\n\n" +
				"var table = map[string]Shower{}\n\nfunc add() { table[\"hub\"] = hub{} }\n\n" + c.src
			test := "package shop\n\nimport (\n\t\"testing\"\n)\n"
			if c.main != "" {
				test = "package shop\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n" + c.main
			}
			r := callbackRepo(t, src, test+"\nfunc TestUse(t *testing.T) { table[\"hub\"].Show() }\n\nfunc TestOther(t *testing.T) {}\n")
			p, res := delOf(t, r)
			if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestUse" {
				t.Fatalf("exit %d, want only TestUse:\n%s", res.Code, r.Run("plan").Stdout)
			}
		})
	}
}

// What init functions and TestMain put into variables is found by the tests
// that use the variables, and by no others.
func TestVariablesFilledBeforeTheTestsAreFollowed(t *testing.T) {
	t.Parallel()
	const table = `package shop

type Shower interface{ Show() string }

type hub struct{}

func (hub) Show() string { return pattern() }

var table = map[string]Shower{}

func Register(name string, s Shower) { table[name] = s }

func Use() string { return table["hub"].Show() }

func Other() string { return "" }
`
	const uses = "\nfunc TestUse(t *testing.T) { Use() }\n\nfunc TestOther(t *testing.T) { Other() }\n"
	for name, c := range map[string]struct{ src, test string }{
		"init":           {table + "\nfunc init() { Register(\"hub\", hub{}) }\n", uses},
		"blank variable": {table + "\nvar _ = func() int { Register(\"hub\", hub{}); return 1 }()\n", uses},
		"TestMain":       {table, "\nfunc TestMain(m *testing.M) { Register(\"hub\", hub{}); m.Run() }\n" + uses},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := callbackRepo(t, c.src, "package shop\n\nimport \"testing\"\n"+c.test)
			p, res := delOf(t, r)
			if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestUse" {
				t.Fatalf("exit %d, want only TestUse:\n%s", res.Code, r.Run("plan").Stdout)
			}
			checkFrames(t, p.Targeted.Tests[0].Path)
		})
	}
}

// What a package puts into the variable of another one matters only in programs
// that have both: the tests of log do not have plug. And a table that only
// holds functions runs none of them while the package starts.
func TestPackagesThatStartMatterOnlyWhereTheyAreLinked(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("log/log.go", "package log\n\nvar root = map[string]string{}\n\nfunc Set(s string) { root[\"\"] = s }\n\nfunc Get() string { return root[\"\"] }\n")
	r.Write("log/log_test.go", "package log\n\nimport \"testing\"\n\nfunc TestLog(t *testing.T) { Get() }\n")
	r.Write("plug/plug.go", "package plug\n\nimport \"example.com/shop/log\"\n\nfunc init() { log.Set(name()) }\n\nfunc name() string { return \"a\" }\n")
	r.Write("table/table.go", "package table\n\nimport \"example.com/shop/log\"\n\nvar Handlers = map[string]func(){\"a\": handle}\n\nfunc handle() { log.Set(value()) }\n\nfunc value() string { return \"a\" }\n")
	r.Write("app/app_test.go", "package app\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/log\"\n\t_ \"example.com/shop/plug\"\n\t_ \"example.com/shop/table\"\n)\n\nfunc TestApp(t *testing.T) { log.Get() }\n")
	r.Commit("init")
	r.Write("plug/plug.go", strings.Replace(mustRead(t, r, "plug/plug.go"), `"a"`, `"b"`, 1))
	p, res := delOf(t, r)
	if len(p.Targeted.Tests) != 1 || pathOf(p.Targeted.Tests[0].Path) != "TestApp>Get>root>init>name" {
		t.Fatalf("exit %d, want only TestApp:\n%s", res.Code, r.Run("plan").Stdout)
	}
	r.Commit("plug")
	r.Write("table/table.go", strings.Replace(mustRead(t, r, "table/table.go"), `return "a"`, `return "b"`, 1))
	if p, res = delOf(t, r); len(p.Targeted.Tests) != 0 {
		t.Fatalf("exit %d, want no test:\n%s", res.Code, r.Run("plan").Stdout)
	}
}

// A test is tied to an implementation of an interface only when it can make one.
func TestOtherImplementationsOfAnInterfaceAreNotFollowed(t *testing.T) {
	t.Parallel()
	r := callbackRepo(t, `package shop

type Store interface{ Save() string }

type Disk struct{}

func (Disk) Save() string { return pattern() }

type Memory struct{}

func (Memory) Save() string { return "" }

func Run(s Store) string { return s.Save() }
`, "package shop\n\nimport \"testing\"\n\nfunc TestDisk(t *testing.T) { Run(Disk{}) }\n\nfunc TestMemory(t *testing.T) { Run(Memory{}) }\n")
	p, res := delOf(t, r)
	if len(p.Targeted.Tests) != 1 || pathOf(p.Targeted.Tests[0].Path) != "TestDisk>Run>Save>pattern" {
		t.Fatalf("exit %d, want only TestDisk:\n%s", res.Code, r.Run("plan").Stdout)
	}
}

// What a package gives to a library while it starts can run in any test of a
// program that has the package. That is not followed, and the plan says so.
func TestCodeGivenToALibraryAtStartIsNoted(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ src, says string }{
		"function": {`package shop

import "net/http"

func init() { http.HandleFunc("/", show) }

func show(w http.ResponseWriter, r *http.Request) { pattern() }
`, "shop.show reaches the change and is given to code outside the module while a package starts (by example.com/shop.init)"},
		"closure, through a function of the module": {`package shop

import "net/http"

func init() { register() }

func register() { http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { pattern() }) }
`, "shop.register reaches the change and is given"},
		"value with a method": {`package shop

import "net/http"

type page struct{}

func (page) ServeHTTP(w http.ResponseWriter, r *http.Request) { pattern() }

func init() { http.Handle("/", page{}) }
`, "shop.(page).ServeHTTP reaches the change and is given"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := callbackRepo(t, c.src, `package shop

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServe(t *testing.T) {
	http.DefaultServeMux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}
`)
			reasons := outsideNotes(t, r, "mux.go")
			if len(reasons) != 1 || !strings.Contains(reasons[0], c.says) {
				t.Fatalf("notes %q", reasons)
			}
			if out := r.Run("plan").Stdout; !strings.Contains(out, "no gaps\n") || !strings.Contains(out, "\nNotes (1; not gaps") || !strings.Contains(out, "The broader tier covers them") || !strings.Contains(out, "run `go test .`") {
				t.Fatalf("text:\n%s", out)
			}
		})
	}
}

// Calls that lose nothing raise no note: a closure is followed through the
// function around it, a callback given to module code through whoever gives it,
// and what the testing package calls runs only when go test selects it.
func TestCallbacksThatAreFollowedAreNotNoted(t *testing.T) {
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
			if reasons := outsideNotes(t, r, "mux.go"); len(reasons) != 0 {
				t.Fatalf("notes %q", reasons)
			}
			if out := r.Run("plan").Stdout; !strings.Contains(out, "-run '^(TestLoad)$'") {
				t.Fatalf("TestLoad not targeted:\n%s", out)
			}
		})
	}
}
