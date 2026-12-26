package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// demo is the main example: rounding the discount keeps the pricing test green
// and breaks a checkout test two packages away.
func demo(t *testing.T) *testrepo.Repo {
	t.Helper()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("pricing/pricing.go", pricingBase)
	r.Write("pricing/pricing_test.go", "package pricing\n\nimport \"testing\"\n\nfunc TestDiscountWholeAmounts(t *testing.T) {\n\tif got := Discount(1000, 10); got != 100 {\n\t\tt.Fatalf(\"got %d\", got)\n\t}\n}\n")
	r.Write("invoice/invoice.go", "package invoice\n\nimport \"example.com/shop/pricing\"\n\nfunc Total(cents, percent int) int {\n\treturn cents - pricing.Discount(cents, percent)\n}\n")
	r.Write("checkout/checkout.go", "package checkout\n\nimport \"example.com/shop/invoice\"\n\nfunc Pay(cents int) int { return invoice.Total(cents, 10) }\n")
	r.Write("checkout/checkout_test.go", "package checkout\n\nimport \"testing\"\n\nfunc TestPayTenPercentOff(t *testing.T) {\n\tif got := Pay(335); got != 302 {\n\t\tt.Fatalf(\"Pay(335) = %d, want 302\", got)\n\t}\n}\n")
	r.Commit("init")
	r.Write("pricing/pricing.go", pricingHead)
	return r
}

func TestSummaryNamesTheSameCommandsAndGapsAsThePlan(t *testing.T) {
	t.Parallel()
	r := demo(t)
	r.Write("prices.csv", "a,b\n") // a gap
	full, summary, text := r.Run("plan", "--json"), r.Run("plan", "--summary", "--json"), r.Run("plan", "--summary")
	var p plan.Plan
	var s plan.Summary
	if err := json.Unmarshal([]byte(full.Stdout), &p); err != nil {
		t.Fatalf("%v\n%s", err, full.Stderr)
	}
	if err := json.Unmarshal([]byte(summary.Stdout), &s); err != nil {
		t.Fatalf("%v\n%s", err, summary.Stderr)
	}
	if full.Code != 3 || summary.Code != 3 || text.Code != 3 {
		t.Errorf("exit codes %d, %d, %d, want 3", full.Code, summary.Code, text.Code)
	}
	if len(p.Targeted.Commands) != 2 || len(s.Targeted.Commands) != 2 || s.Targeted.Tests != 2 || s.Broader.Total != len(p.Broader.Packages) {
		t.Fatalf("plan %+v\nsummary %+v", p.Targeted.Commands, s)
	}
	for i, c := range p.Targeted.Commands {
		if s.Targeted.Commands[i].Command != c.Command || !strings.Contains(text.Stdout, c.Command) {
			t.Errorf("command %q is not in the summary", c.Command)
		}
	}
	if len(p.Gaps) != 1 || len(s.Gaps.Items) != 1 || s.Gaps.Items[0] != p.Gaps[0] || !strings.Contains(text.Stdout, "prices.csv") {
		t.Errorf("gaps: plan %+v, summary %+v", p.Gaps, s.Gaps)
	}
	if strings.Contains(summary.Stdout, "\"path\"") || strings.Contains(text.Stdout, "-> example.com") {
		t.Error("the summary has call paths")
	}
}
