package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type declFrame struct {
	Package, Receiver, Name, File, Kind string
	Line                                int
}

type declPlan struct {
	Result       string `json:"result"`
	Declarations []struct {
		Kind, Package, Name, File string
		Line                      int
	} `json:"changed_declarations"`
	Affected []struct {
		declFrame
		IsTest bool        `json:"is_test"`
		Path   []declFrame `json:"path"`
	} `json:"affected_functions"`
	Targeted struct {
		Tests []struct {
			Name string
			Path []declFrame
		}
		Reason string
	}
	Broader struct {
		Packages []struct{ Package, Reason string }
	}
	Gaps []struct{ File, Reason string }
}

func declsOf(t *testing.T, r *testrepo.Repo) (declPlan, testrepo.Result) {
	t.Helper()
	res := r.Run("plan", "--json")
	var p declPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	if again := r.Run("plan", "--json").Stdout; again != res.Stdout {
		t.Fatal("output differs between runs")
	}
	return p, res
}

// targeted renders each targeted test as its path: TestX>Fn>const:K.
func (p declPlan) targeted() map[string]string {
	out := map[string]string{}
	for _, tt := range p.Targeted.Tests {
		var s []string
		for _, f := range tt.Path {
			if f.Kind != "" {
				s = append(s, f.Kind+":"+f.Name)
			} else {
				s = append(s, f.Name)
			}
		}
		out[tt.Name] = strings.Join(s, ">")
	}
	return out
}

func (p declPlan) wantTargeted(t *testing.T, want map[string]string) {
	t.Helper()
	got := p.targeted()
	if len(got) != len(want) {
		t.Fatalf("targeted %v, want %v\ndecls %+v gaps %+v", got, want, p.Declarations, p.Gaps)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("targeted %v, want %v", got, want)
		}
	}
}

func shopWith(t *testing.T, files map[string]string) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	for f, c := range files {
		r.Write(f, c)
	}
	return r
}

const testPrefix = "package a\n\nimport \"testing\"\n\n"

func TestChangedConstantTargetsTestsThroughReferenceAndCallPath(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":      "package a\n\nconst Rate = 2\n\nfunc Total(x int) int { return x * Rate }\n\nfunc Pay(x int) int { return Total(x) }\n\nfunc Unrelated() int { return 1 }\n",
		"a/a_test.go": testPrefix + "func TestPay(t *testing.T) { Pay(1) }\n\nfunc TestUnrelated(t *testing.T) { Unrelated() }\n\nfunc TestDirect(t *testing.T) { _ = Rate }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(mustRead(t, r, "a/a.go"), "Rate = 2", "Rate = 3", 1))
	p, res := declsOf(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 || len(p.Declarations) != 1 || p.Declarations[0].Kind != "const" || p.Declarations[0].Name != "Rate" || p.Declarations[0].Line != 3 {
		t.Fatalf("code %d %+v", res.Code, p)
	}
	p.wantTargeted(t, map[string]string{"TestPay": "TestPay>Pay>Total>const:Rate", "TestDirect": "TestDirect>const:Rate"})
	last := p.Targeted.Tests[0].Path
	if f := last[len(last)-1]; f.Kind != "const" || f.File != "a/a.go" || f.Line != 3 || f.Package != "example.com/shop/a" {
		t.Fatalf("last frame %+v", f)
	}
	text := r.Run("plan").Stdout
	for _, want := range []string{"0 changed function(s), 1 changed declaration(s), no gaps", "const example.com/shop/a.Rate  a/a.go:3", "    -> refers to const example.com/shop/a.Rate  a/a.go:3"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
}

func TestConstantAndUnrelatedFunctionInOneFileReportBothTests(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":      "package a\n\nconst Rate = 2\n\nfunc Total() int { return Rate }\n\nfunc Other() int { return 1 }\n",
		"a/a_test.go": testPrefix + "func TestTotal(t *testing.T) { Total() }\n\nfunc TestOther(t *testing.T) { Other() }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.NewReplacer("Rate = 2", "Rate = 3", "Other() int { return 1 }", "Other() int { return 2 }").Replace(mustRead(t, r, "a/a.go")))
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestTotal": "TestTotal>Total>const:Rate", "TestOther": "TestOther>Other"})
}

func TestConstantDefinedFromAnotherConstantIsFollowed(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":      "package a\n\nconst Base = 1\n\nconst Rate = Base * 2\n\nconst Max Level = Rate + 1\n\ntype Level int\n\nfunc F() Level { return Max }\n",
		"a/a_test.go": testPrefix + "func TestF(t *testing.T) { F() }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(mustRead(t, r, "a/a.go"), "Base = 1", "Base = 5", 1))
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestF": "TestF>F>const:Max>const:Rate>const:Base"})
}

func TestIotaInsertionChangesLaterConstantsOnly(t *testing.T) {
	t.Parallel()
	src := "package a\n\ntype Color int\n\nconst (\n\tRed Color = iota\n\tGreen\n\tBlue\n)\n\nfunc IsRed(c Color) bool { return c == Red }\n\nfunc IsGreen(c Color) bool { return c == Green }\n\nfunc IsBlue(c Color) bool { return c == Blue }\n"
	r := shopWith(t, map[string]string{
		"a/a.go":      src,
		"a/a_test.go": testPrefix + "func TestRed(t *testing.T) { IsRed(0) }\n\nfunc TestGreen(t *testing.T) { IsGreen(0) }\n\nfunc TestBlue(t *testing.T) { IsBlue(0) }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "\tGreen\n", "\tYellow\n\tGreen\n", 1))
	p, res := declsOf(t, r)
	var got []string
	for _, d := range p.Declarations {
		got = append(got, d.Name)
	}
	if res.Code != 0 || strings.Join(got, ",") != "Blue,Green,Yellow" {
		t.Fatalf("code %d declarations %v", res.Code, got)
	}
	p.wantTargeted(t, map[string]string{"TestGreen": "TestGreen>IsGreen>const:Green", "TestBlue": "TestBlue>IsBlue>const:Blue"})
}

func TestImplicitRepetitionFollowsTheRepeatedValue(t *testing.T) {
	t.Parallel()
	src := "package a\n\nconst (\n\tA = 10\n\tB\n)\n\nfunc F() int { return B }\n"
	r := shopWith(t, map[string]string{"a/a.go": src, "a/a_test.go": testPrefix + "func TestF(t *testing.T) { F() }\n"})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "A = 10", "A = 11", 1))
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestF": "TestF>F>const:B"})
}

func TestCommentsAndAlignmentDoNotChangeDeclarations(t *testing.T) {
	t.Parallel()
	src := "package a\n\nconst (\n\tA = 1\n\tLonger = 2\n)\n\ntype T struct {\n\tX int `json:\"x\"`\n\tName string\n}\n"
	r := shopWith(t, map[string]string{"a/a.go": src})
	r.Commit("init")
	// gofmt-style realignment, a new comment, a trailing comment
	r.Write("a/a.go", "package a\n\nconst (\n\tA      = 1 // one\n\tLonger = 2\n)\n\n// T is a thing.\ntype T struct {\n\tX    int    `json:\"x\"`\n\tName string // who\n}\n")
	p, res := declsOf(t, r)
	if res.Code != 0 || len(p.Declarations) != 0 || len(p.Gaps) != 0 {
		t.Fatalf("code %d %+v", res.Code, p)
	}
	// A tag or a value does count.
	r.Write("a/a.go", strings.Replace(src, `json:"x"`, `json:"y"`, 1))
	if p, _ = declsOf(t, r); len(p.Declarations) != 1 || p.Declarations[0].Name != "T.X" || p.Declarations[0].Kind != "field" {
		t.Fatalf("tag: %+v", p.Declarations)
	}
}

func TestStructFieldTargetsItsUsersNotEveryUserOfTheType(t *testing.T) {
	t.Parallel()
	src := "package a\n\ntype User struct {\n\tName string\n\tAge  int\n}\n\nfunc NameOf(u User) string { return u.Name }\n\nfunc AgeOf(u User) int { return int(u.Age) }\n\nfunc Make() User { return User{Name: \"x\", Age: 1} }\n\nfunc Pass(u User) User { return u }\n\nfunc Positional() User { return User{\"x\", 1} }\n"
	r := shopWith(t, map[string]string{
		"a/a.go":      src,
		"a/a_test.go": testPrefix + "func TestName(t *testing.T) { NameOf(User{}) }\n\nfunc TestAge(t *testing.T) { AgeOf(User{}) }\n\nfunc TestPass(t *testing.T) { Pass(User{}) }\n\nfunc TestMake(t *testing.T) { Make() }\n\nfunc TestPositional(t *testing.T) { Positional() }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "Age  int", "Age  int64", 1))
	p, _ := declsOf(t, r)
	if len(p.Declarations) != 1 || p.Declarations[0].Name != "User.Age" {
		t.Fatalf("%+v", p.Declarations)
	}
	got := p.targeted()
	// TestAge, TestMake and TestPositional name the field (a literal key, a selector or a position);
	// TestName and TestPass only select another field or pass the value along.
	for _, name := range []string{"TestAge", "TestMake", "TestPositional"} {
		if !strings.HasSuffix(got[name], "field:User.Age") {
			t.Fatalf("%s: %v", name, got)
		}
	}
	for _, name := range []string{"TestName", "TestPass"} {
		if _, ok := got[name]; ok {
			t.Fatalf("%s should not be targeted by a change to Age: %v", name, got)
		}
	}
}

func TestStructTagChangeReachesCodeThatMarshalsTheType(t *testing.T) {
	t.Parallel()
	src := "package a\n\nimport \"encoding/json\"\n\ntype User struct {\n\tName string `json:\"name\"`\n}\n\nfunc Encode(u User) []byte { b, _ := json.Marshal(u); return b }\n\nfunc Plain(u User) string { return u.Name }\n\nfunc Show(u User) string { return \"\" }\n"
	r := shopWith(t, map[string]string{
		"a/a.go":      src,
		"a/a_test.go": testPrefix + "func TestEncode(t *testing.T) { Encode(User{}) }\n\nfunc TestShow(t *testing.T) { Show(User{}) }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, `json:"name"`, `json:"full_name"`, 1))
	p, _ := declsOf(t, r)
	got := p.targeted()
	if !strings.HasSuffix(got["TestEncode"], ">field:User.Name") || got["TestShow"] != "" {
		t.Fatalf("%v", got)
	}
}

func TestChangedTypeReachesTypeSwitchConversionAndConstraintUsers(t *testing.T) {
	t.Parallel()
	src := "package a\n\ntype Celsius float64\n\nfunc Switch(v any) bool {\n\tswitch v.(type) {\n\tcase Celsius:\n\t\treturn true\n\t}\n\treturn false\n}\n\nfunc Convert(f float64) float64 { return float64(Celsius(f)) }\n\ntype Num interface{ ~int | Celsius }\n\nfunc Sum[T Num](a, b T) T { return a + b }\n\nfunc Other() int { return 1 }\n"
	r := shopWith(t, map[string]string{
		"a/a.go":      src,
		"a/a_test.go": testPrefix + "func TestSwitch(t *testing.T) { Switch(1) }\n\nfunc TestConvert(t *testing.T) { Convert(1) }\n\nfunc TestSum(t *testing.T) { Sum(Celsius(1), 2) }\n\nfunc TestOther(t *testing.T) { Other() }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "type Celsius float64", "type Celsius float32", 1))
	p, _ := declsOf(t, r)
	got := p.targeted()
	if got["TestSwitch"] != "TestSwitch>Switch>type:Celsius" || got["TestConvert"] != "TestConvert>Convert>type:Celsius" || got["TestOther"] != "" ||
		got["TestSum"] == "" {
		t.Fatalf("%v", got)
	}
	if !strings.Contains(got["TestSum"], "type:Num>type:Celsius") && !strings.HasSuffix(got["TestSum"], "type:Celsius") {
		t.Fatalf("constraint path %q", got["TestSum"])
	}
}

func TestTypeChangeFollowsEmbeddingAndFields(t *testing.T) {
	t.Parallel()
	src := "package a\n\ntype Inner struct{ N int }\n\ntype Outer struct{ Inner }\n\ntype Holder struct{ O Outer }\n\nfunc Get(h Holder) int { return int(h.O.N) }\n"
	r := shopWith(t, map[string]string{"a/a.go": src, "a/a_test.go": testPrefix + "func TestGet(t *testing.T) { Get(Holder{}) }\n"})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "N int", "N int64", 1))
	p, _ := declsOf(t, r)
	if got := p.targeted()["TestGet"]; got != "TestGet>Get>field:Inner.N" {
		t.Fatalf("%q", got)
	}
}

func TestPackageVariableInitializerChangeReachesReadersAndWriters(t *testing.T) {
	t.Parallel()
	src := "package a\n\nvar Limit = 10\n\nvar Names = []string{\"a\"}\n\nfunc Read() int { return Limit }\n\nfunc Write() { Limit = 5 }\n\nfunc Unrelated() int { return len(Names) }\n"
	r := shopWith(t, map[string]string{
		"a/a.go":      src,
		"a/a_test.go": testPrefix + "func TestRead(t *testing.T) { Read() }\n\nfunc TestWrite(t *testing.T) { Write() }\n\nfunc TestUnrelated(t *testing.T) { Unrelated() }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "Limit = 10", "Limit = 20", 1))
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestRead": "TestRead>Read>var:Limit", "TestWrite": "TestWrite>Write>var:Limit"})
}

func TestVariableInitializedFromAnotherVariableIsFollowed(t *testing.T) {
	t.Parallel()
	src := "package a\n\nvar base = 1\n\nvar Derived = base + 1\n\nfunc F() int { return Derived }\n"
	r := shopWith(t, map[string]string{"a/a.go": src, "a/a_test.go": testPrefix + "func TestF(t *testing.T) { F() }\n"})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "base = 1", "base = 2", 1))
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestF": "TestF>F>var:Derived>var:base"})
}

func TestBlankInterfaceCheckIsNotAGapOrADeclaration(t *testing.T) {
	t.Parallel()
	src := "package a\n\ntype I interface{ M() }\n\ntype T struct{}\n\nfunc (T) M() {}\n\nvar _ I = T{}\n"
	r := shopWith(t, map[string]string{"a/a.go": src})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "var _ I = T{}", "var _ I = (*T)(nil)", 1))
	p, res := declsOf(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 || len(p.Declarations) != 0 {
		t.Fatalf("code %d %+v", res.Code, p)
	}
}

func TestDeclarationNoFunctionRefersToGoesToBroaderTierWithReason(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":      "package a\n\nconst Unused = 1\n",
		"a/a_test.go": testPrefix + "func TestA(t *testing.T) {}\n",
	})
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nconst Unused = 2\n")
	p, res := declsOf(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 || len(p.Declarations) != 1 || len(p.Broader.Packages) != 1 {
		t.Fatalf("code %d %+v", res.Code, p)
	}
	if !strings.Contains(p.Broader.Packages[0].Reason, "changed const Unused that no function in the module refers to") {
		t.Fatalf("reason %q", p.Broader.Packages[0].Reason)
	}
	if !strings.Contains(p.Targeted.Reason, "refers to a changed declaration") {
		t.Fatalf("targeted reason %q", p.Targeted.Reason)
	}
}

func TestRemovedDeclarationsStayGaps(t *testing.T) {
	t.Parallel()
	src := "package a\n\nconst Old = 1\n\ntype T struct {\n\tA int\n\tB int\n}\n\nvar V = 1\n"
	r := shopWith(t, map[string]string{"a/a.go": src})
	r.Commit("init")
	r.Write("a/a.go", strings.NewReplacer("const Old = 1\n\n", "", "\tB int\n", "").Replace(src))
	p, res := declsOf(t, r)
	var reasons string
	for _, g := range p.Gaps {
		reasons += g.Reason + ";"
	}
	if res.Code != 3 || !strings.Contains(reasons, "const Old removed") || !strings.Contains(reasons, "field T.B removed") {
		t.Fatalf("code %d %s", res.Code, reasons)
	}
}

func TestInterfaceMethodChangeReachesCallersThroughTheInterface(t *testing.T) {
	t.Parallel()
	src := "package a\n\ntype Pricer interface {\n\tPrice(x int) int\n\tName() string\n}\n\ntype flat struct{}\n\nfunc (flat) Price(x int) int { return x }\n\nfunc (flat) Name() string { return \"\" }\n\nfunc Quote(p Pricer) int { return p.Price(1) }\n\nfunc Label(p Pricer) string { return p.Name() }\n"
	r := shopWith(t, map[string]string{
		"a/a.go":      src,
		"a/a_test.go": testPrefix + "func TestQuote(t *testing.T) { Quote(flat{}) }\n\nfunc TestLabel(t *testing.T) { Label(flat{}) }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "Price(x int) int\n", "Price(x int) (r int)\n", 1))
	p, _ := declsOf(t, r)
	if len(p.Declarations) != 1 || p.Declarations[0].Kind != "method" || p.Declarations[0].Name != "Pricer.Price" {
		t.Fatalf("%+v", p.Declarations)
	}
	if got := p.targeted()["TestQuote"]; got != "TestQuote>Quote>method:Pricer.Price" {
		t.Fatalf("%q in %v", got, p.targeted())
	}
	if _, ok := p.targeted()["TestLabel"]; ok {
		t.Fatalf("Name was not changed: %v", p.targeted())
	}
}

func TestConstantInAnotherPackageIsReachedAcrossImports(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"pricing/pricing.go":   "package pricing\n\nconst Rate = 2\n",
		"invoice/invoice.go":   "package invoice\n\nimport \"example.com/shop/pricing\"\n\nfunc Total(x int) int { return x * pricing.Rate }\n",
		"checkout/checkout.go": "package checkout\n\nimport \"example.com/shop/invoice\"\n\nfunc Pay(x int) int { return invoice.Total(x) }\n",
		"checkout/c_test.go":   "package checkout\n\nimport \"testing\"\n\nfunc TestPay(t *testing.T) { Pay(1) }\n",
	})
	r.Commit("init")
	r.Write("pricing/pricing.go", "package pricing\n\nconst Rate = 3\n")
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestPay": "TestPay>Pay>Total>const:Rate"})
}

func TestEmbeddedVariableChangeIsMappedButKeepsItsDirectiveGap(t *testing.T) {
	t.Parallel()
	src := "package a\n\nimport _ \"embed\"\n\n//go:embed a.txt\nvar S string\n\nfunc Read() string { return S }\n"
	r := shopWith(t, map[string]string{"a/a.go": src, "a/a.txt": "x\n", "a/a_test.go": testPrefix + "func TestRead(t *testing.T) { Read() }\n"})
	r.Commit("init")
	r.Write("a/b.txt", "y\n")
	r.Write("a/a.go", strings.Replace(src, "a.txt", "b.txt", 1))
	p, res := declsOf(t, r)
	if res.Code != 3 || len(p.Gaps) == 0 || len(p.Declarations) != 1 || p.Declarations[0].Name != "S" {
		t.Fatalf("code %d %+v", res.Code, p)
	}
	p.wantTargeted(t, map[string]string{"TestRead": "TestRead>Read>var:S"})
}

func TestNewDeclarationUsedByChangedCodeAndExternalTestPackage(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":        "package a\n\nconst K = 1\n\nfunc F() int { return K }\n",
		"a/a_x_test.go": "package a_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/a\"\n)\n\nfunc TestF(t *testing.T) { a.F() }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nconst K = 2\n\nfunc F() int { return K }\n")
	p, _ := declsOf(t, r)
	p.wantTargeted(t, map[string]string{"TestF": "TestF>F>const:K"})
}
