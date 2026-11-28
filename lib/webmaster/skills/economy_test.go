package skills_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
	"github.com/Napam/beaverdream/lib/webmaster/skills"
)

const economyHarness = `
const fs = require('fs')
const vm = require('vm')
const src = fs.readFileSync(process.argv[2], 'utf8')
const cases = JSON.parse(process.argv[3])
const ctx = {}
vm.createContext(ctx)
vm.runInContext(src, ctx)
const e = ctx.economy
const out = { globals: Object.keys(ctx) }

out.totals = cases.totals.map((c) => e.price(c.base, c.growth, c.held, c.n))
out.fmt = cases.fmt.map((n) => e.fmt(n))

const schema = {
  coins: { op: 'counter', scope: 'visitor', max: 1e9, earn: {} },
  gems: { op: 'counter', scope: 'visitor', max: 1000, per_hour: 50 },
  mine: { op: 'recipe', cost: { coins: 100 }, gain: { drills: 1 }, growth: 1.15 },
  vault: { op: 'recipe', cost: { coins: 2e9 }, gain: { vaults: 1 } },
  crown: { op: 'recipe', cost: { gems: 60 }, gain: { crowns: 1 } },
  ok: { op: 'recipe', cost: { gems: 40 }, gain: { oks: 1 } }
}
const p = e.pace(schema, { coins: 10, gems: 1 })
out.pace = {
  mine: [p.mine.seconds, p.mine.warnings.length],
  vault: p.vault.warnings.length,
  crown: p.crown.warnings.length,
  ok: [p.ok.seconds, p.ok.warnings.length],
  none: e.pace(schema, {}).mine.seconds === Infinity,
  skipsCounters: Object.keys(p).join(',')
}
console.log(JSON.stringify(out))
`

func TestEconomyReferenceCore(t *testing.T) {
	type total struct {
		Base   int64   `json:"base"`
		Growth float64 `json:"growth"`
		Held   int64   `json:"held"`
		N      int64   `json:"n"`
	}
	totals := []total{
		{15, 0, 3, 4},
		{15, 1, 10, 3},
		{15, 1.15, 0, 3},
		{15, 1.15, 10, 1},
		{100, 2, 0, 3},
		{100, 2, 10, 1},
		{100, 2, 60, 1},
		{100, 2, 50, 3},
		{1, 1.5, 3, 1},
		{webmaster.MaxVisitorHolding, 2, 5, 1},
		{15, 1.15, 5, 0},
		{50, 1.07, 25, 100},
		{10, 1.18, 120, 40},
	}
	fmtIn := []float64{0, 999, 1000, 1234, 1.2e6, 999999, 3.45e9, 5.67e12, 1e15}
	scenario, err := json.Marshal(map[string]any{"totals": totals, "fmt": fmtIn})
	if err != nil {
		t.Fatal(err)
	}
	out := jsrun.Run(t, economyBody(t), economyHarness, string(scenario))
	t.Logf("%s", out)
	var got struct {
		Globals []string
		Totals  []float64
		Fmt     []string
		Pace    struct {
			Mine          []float64
			Vault, Crown  int
			Ok            []float64
			None          bool
			SkipsCounters string
		}
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if len(got.Globals) != 1 || got.Globals[0] != "economy" {
		t.Errorf("the core declares globals %v, want only economy", got.Globals)
	}
	for i, c := range totals {
		want := webmaster.RecipeTotal(c.Base, c.Growth, c.Held, c.N)
		if int64(got.Totals[i]) != want {
			t.Errorf("price(%d, %v, %d, %d) = %v, Go RecipeTotal = %d",
				c.Base, c.Growth, c.Held, c.N, got.Totals[i], want)
		}
	}
	wantFmt := "[0 999 1K 1.2K 1.2M 999.9K 3.4B 5.6T 1.0e15]"
	if fmt.Sprint(got.Fmt) != wantFmt {
		t.Errorf("fmt = %v, want %s", got.Fmt, wantFmt)
	}
	if got.Pace.Mine[0] != 10 || got.Pace.Mine[1] != 0 {
		t.Errorf("a 100 coin recipe at 10 a second = %v, want 10 s and no warning", got.Pace.Mine)
	}
	if got.Pace.Vault != 1 || got.Pace.Crown != 1 || got.Pace.Ok[1] != 0 || got.Pace.Ok[0] != 40 {
		t.Errorf("warnings over max %d, over per_hour %d, fine recipe %v; want 1, 1, [40 0]",
			got.Pace.Vault, got.Pace.Crown, got.Pace.Ok)
	}
	if !got.Pace.None || got.Pace.SkipsCounters != "mine,vault,crown,ok" {
		t.Errorf(
			"no income = infinite %v, recipes listed %q",
			got.Pace.None,
			got.Pace.SkipsCounters,
		)
	}
}

func economyBody(t *testing.T) string {
	t.Helper()
	body, ok := skills.Body("economy")
	if !ok {
		t.Fatal("economy is not registered")
	}
	return body
}
