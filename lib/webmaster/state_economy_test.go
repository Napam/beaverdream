package webmaster

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// economyHarness boots the real runtime again for each scenario, on a fake
// clock and a server that answers at once. Time only moves when the scenario
// advances it, so the spacing between requests is exact.
const economyHarness = `
const fs = require('fs')
const src = fs.readFileSync(process.argv[2], 'utf8')
const cases = JSON.parse(process.argv[3] || 'null') || []

let now = 1000000
let timers = []
let seq = 0
Date.now = () => now
global.setTimeout = (fn, ms) => { const id = ++seq; timers.push({ id, at: now + ms, fn }); return id }
global.clearTimeout = (id) => { timers = timers.filter((t) => t.id !== id) }
const flush = async () => { for (let i = 0; i < 40; i++) await Promise.resolve() }
async function advance(ms) {
  const end = now + ms
  await flush()
  for (;;) {
    timers.sort((a, b) => a.at - b.at)
    const t = timers[0]
    if (!t || t.at > end) break
    timers.shift()
    now = Math.max(now, t.at)
    t.fn()
    await flush()
  }
  now = end
  await flush()
}

const page = { textContent: '', setAttribute() {}, getAttribute: () => null, addEventListener() {}, appendChild() {} }
let reports = []
let log = []
global.document = {
  hidden: false,
  getElementById: (id) => (id === 'bd-journal' ? page : null),
  createElement: () => ({ setAttribute() {}, getAttribute: () => null, addEventListener() {}, appendChild() {} }),
  body: page,
  documentElement: page,
  addEventListener() {},
  dispatchEvent() {}
}
global.window = global
global.addEventListener = () => {}
Object.defineProperty(global, 'navigator', {
  value: { sendBeacon: (url) => { reports.push(url); return true } },
  configurable: true
})
global.Blob = function () {}
global.CustomEvent = function () {}
global.fetch = async (url) => {
  log.push({ url, at: now })
  const refused = url.includes('spend=999')
  return {
    ok: !refused,
    status: refused ? 409 : 200,
    json: async () => (refused ? { ok: false, reason: 'short' } : { ok: true, mine: { coins: log.length } })
  }
}

function boot(conf) {
  page.textContent = JSON.stringify(Object.assign({ visitor: 'me', keys: {}, mine: {}, tops: {} }, conf))
  log = []
  reports = []
  eval(src)
  return bd.state
}

;(async () => {
  const out = {}

  // Ten adds in 100 ms.
  let s = boot({})
  let calls = []
  for (let i = 0; i < 10; i++) {
    calls.push(s.add('coins', 1))
    await advance(10)
  }
  await advance(1000)
  out.burst = { log, results: await Promise.all(calls) }

  // One key is spaced; another key is not spaced against it.
  s = boot({})
  calls = [s.add('coins', 1), s.spend('coins', 1), s.add('coins', 1), s.add('gems', 1), s.trade('buy')]
  await advance(2000)
  await Promise.all(calls)
  out.spacing = { log }

  // No-ops send nothing and resolve ok with the page's counts.
  s = boot({ mine: { coins: 7 } })
  const noops = await Promise.all([
    s.add('coins', 0), s.add('coins', -3), s.add('coins', NaN), s.add('coins', 0.5),
    s.add('coins', Infinity), s.add('coins', 'abc')
  ])
  out.noops = { log: log.slice(), results: noops }
  s.add('coins', 2.7)
  await advance(1000)
  out.floored = { log }

  // Chunks stay under the amount cap, and the caller gets one result.
  s = boot({})
  const big = s.add('coins', 2500000000000)
  await advance(2000)
  out.chunks = { log, result: await big }

  // Order across ops that touch the same names is kept.
  s = boot({ recipes: { buy: { cost: { coins: 5 }, gain: { rod: 1 } } } })
  calls = [
    s.add('coins', 1), s.spend('coins', 2), s.add('coins', 4),
    s.add('rod', 1), s.trade('buy', 3), s.add('rod', 1), s.trade('buy', 1)
  ]
  await advance(5000)
  await Promise.all(calls)
  out.order = { log }

  // A refusal resolves and never reaches the beacon.
  s = boot({})
  const refused = s.spend('coins', 999)
  await advance(1000)
  out.refusal = { result: await refused, reports }

  // The live count follows the server's clock, not the device's.
  s = boot({ mine: { coins: 100, rod: 3 }, rates: { coins: 5 }, mineAt: now + 4000000 })
  out.live = { start: s.live('coins'), rod: s.live('rod'), missing: s.live('none') }
  await advance(2000)
  out.live.later = s.live('coins')
  s.mine = { coins: 1000000000000 - 3 }
  s._clock(now + 4000000)
  await advance(10000)
  out.live.capped = s.live('coins')
  s.mine = { coins: 50 }
  s.rates = {}
  out.live.noRate = s.live('coins')
  s.mine = { coins: 10 }
  s.rates = { coins: 2 }
  s._clock(now + 123)
  await advance(1500)
  out.live.rearmed = s.live('coins')
  out.live.mineAt = s.mineAt

  // Prices, from cases the Go side computed.
  const priced = []
  for (const c of cases) {
    const recipes = { r: { cost: { coins: c.base }, gain: { g: 1 }, growth: c.growth || undefined } }
    s = boot({ recipes, mine: { g: c.held } })
    priced.push(s.price('r', c.n))
  }
  out.priced = priced
  s = boot({ recipes: { two: { cost: { coins: 5, gem: 2 }, gain: { x: 1 } } } })
  out.flat = { three: s.price('two', 3), one: s.price('two'), unknown: s.price('nope'), zero: s.price('two', 0) }
  s = boot({
    recipes: { grow: { cost: { cookies: 15 }, gain: { cursor: 1 }, growth: 1.15 } },
    mine: { cursor: 0 }, rates: { cursor: 1 }, mineAt: now
  })
  out.priceLive = { before: s.price('grow') }
  s = boot({})
  calls = [s.trade('buy', 3), s.trade('buy'), s.trade('buy', 1)]
  await advance(2000)
  await Promise.all(calls)
  out.tradeCount = log.map((l) => l.url)

  console.log(JSON.stringify(out))
})()
`

type economyLog struct {
	URL string  `json:"url"`
	At  float64 `json:"at"`
}

type economyResult struct {
	OK     bool             `json:"ok"`
	Reason string           `json:"reason"`
	Mine   map[string]int64 `json:"mine"`
}

type economyOut struct {
	Burst struct {
		Log     []economyLog    `json:"log"`
		Results []economyResult `json:"results"`
	} `json:"burst"`
	Spacing struct {
		Log []economyLog `json:"log"`
	} `json:"spacing"`
	Noops struct {
		Log     []economyLog    `json:"log"`
		Results []economyResult `json:"results"`
	} `json:"noops"`
	Floored struct {
		Log []economyLog `json:"log"`
	} `json:"floored"`
	Chunks struct {
		Log    []economyLog  `json:"log"`
		Result economyResult `json:"result"`
	} `json:"chunks"`
	Order struct {
		Log []economyLog `json:"log"`
	} `json:"order"`
	Refusal struct {
		Result  economyResult `json:"result"`
		Reports []string      `json:"reports"`
	} `json:"refusal"`
	Live struct {
		Start   int64   `json:"start"`
		Rod     int64   `json:"rod"`
		Missing int64   `json:"missing"`
		Later   int64   `json:"later"`
		Capped  int64   `json:"capped"`
		NoRate  int64   `json:"noRate"`
		Rearmed int64   `json:"rearmed"`
		MineAt  float64 `json:"mineAt"`
	} `json:"live"`
	Priced []map[string]int64 `json:"priced"`
	Flat   struct {
		Three   map[string]int64 `json:"three"`
		One     map[string]int64 `json:"one"`
		Unknown map[string]int64 `json:"unknown"`
		Zero    map[string]int64 `json:"zero"`
	} `json:"flat"`
	PriceLive struct {
		Before map[string]int64 `json:"before"`
	} `json:"priceLive"`
	TradeCount []string `json:"tradeCount"`
}

type priceCase struct {
	Base   int64   `json:"base"`
	Growth float64 `json:"growth"`
	Held   int64   `json:"held"`
	N      int64   `json:"n"`
}

func urls(log []economyLog) []string {
	out := make([]string, len(log))
	for i, l := range log {
		out[i] = l.URL
	}
	return out
}

func runEconomy(t *testing.T, cases []priceCase) economyOut {
	t.Helper()
	scenario, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	raw := jsrun.Run(t, JournalRuntime, economyHarness, string(scenario))
	var got economyOut
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, raw)
	}
	return got
}

// The Go price curve is the reference: every case here is computed by
// RecipeTotal, and the browser's price must give the same number. The first
// rows are TestRecipePriceTable's cases.
func priceCases() []priceCase {
	return []priceCase{
		{15, 0, 10, 1},
		{15, 1, 10, 1},
		{15, 1.15, 0, 1},
		{15, 1.15, 1, 1},
		{15, 1.15, 10, 1},
		{100, 2, 10, 1},
		{100, 2, 60, 1},
		{1, 1.5, 3, 1},
		{MaxVisitorHolding, 2, 5, 1},
		{15, 0, 3, 4},
		{15, 1.15, 0, 3},
		{100, 2, 0, 3},
		{100, 2, 50, 3},
		{15, 1.15, 5, 0},
		{15, 1.15, 5, 100},
		{7, 1.07, 40, 25},
		{3, 0, 0, 100},
	}
}

func TestStateRuntimeMergesAndSpacesAdds(t *testing.T) {
	got := runEconomy(t, nil)

	// Ten adds across 100 ms leave in at most two requests, and no unit is lost.
	if n := len(got.Burst.Log); n < 1 || n > 2 {
		t.Fatalf("burst sent %d requests: %q", n, urls(got.Burst.Log))
	}
	total := 0
	for _, l := range got.Burst.Log {
		n, err := strconv.Atoi(l.URL[strings.Index(l.URL, "?add=")+5:])
		if err != nil {
			t.Fatalf("burst url %q", l.URL)
		}
		total += n
	}
	if total != 10 {
		t.Errorf("burst amounts sum to %d, want 10: %q", total, urls(got.Burst.Log))
	}
	if len(got.Burst.Results) != 10 {
		t.Fatalf("burst results = %d", len(got.Burst.Results))
	}
	for i, r := range got.Burst.Results {
		if !r.OK {
			t.Errorf("burst call %d = %+v, want ok", i, r)
		}
	}
	// A call merged into a request gets that request's one answer.
	if len(got.Burst.Log) == 2 {
		a, b := got.Burst.Results[0], got.Burst.Results[9]
		if a.Mine["coins"] == b.Mine["coins"] {
			t.Errorf("first and last calls share an answer across two requests: %+v %+v", a, b)
		}
	}
	if len(got.Burst.Log) == 2 && got.Burst.Log[1].At-got.Burst.Log[0].At < 260 {
		t.Errorf("burst requests %v ms apart, want at least 260",
			got.Burst.Log[1].At-got.Burst.Log[0].At)
	}

	// Requests to one key are at least 260 ms apart; other keys are not held
	// back by that gap, only by the calls ahead of them.
	log := got.Spacing.Log
	want := []string{
		"/state/coins?add=1", "/state/coins?spend=1", "/state/coins?add=1",
		"/state/gems?add=1", "/state/buy",
	}
	if len(log) != len(want) {
		t.Fatalf("spacing log = %q, want %q", urls(log), want)
	}
	for i := range want {
		if log[i].URL != want[i] {
			t.Fatalf("spacing log = %q, want %q", urls(log), want)
		}
	}
	if log[1].At-log[0].At < 260 || log[2].At-log[1].At < 260 {
		t.Errorf("coins requests at %v %v %v, want 260 ms apart", log[0].At, log[1].At, log[2].At)
	}
	if log[3].At != log[2].At || log[4].At != log[2].At {
		t.Errorf("gems and buy waited on coins: %v %v %v", log[2].At, log[3].At, log[4].At)
	}
}

func TestStateRuntimeAddNoOpsSendNothing(t *testing.T) {
	got := runEconomy(t, nil)
	if len(got.Noops.Log) != 0 {
		t.Fatalf("no-op adds sent %q", urls(got.Noops.Log))
	}
	for i, r := range got.Noops.Results {
		if !r.OK || r.Mine["coins"] != 7 {
			t.Errorf("no-op %d = %+v, want ok with the page's mine", i, r)
		}
	}
	if u := urls(got.Floored.Log); len(u) != 1 || u[0] != "/state/coins?add=2" {
		t.Errorf("add(2.7) sent %q, want add=2", u)
	}
}

func TestStateRuntimeSplitsAddsAtTheAmountCap(t *testing.T) {
	got := runEconomy(t, nil)
	want := []string{
		"/state/coins?add=1000000000000", "/state/coins?add=1000000000000",
		"/state/coins?add=500000000000",
	}
	u := urls(got.Chunks.Log)
	if len(u) != len(want) {
		t.Fatalf("chunks = %q, want %q", u, want)
	}
	for i := range want {
		if u[i] != want[i] {
			t.Fatalf("chunks = %q, want %q", u, want)
		}
	}
	if !got.Chunks.Result.OK {
		t.Errorf("a split add = %+v, want ok", got.Chunks.Result)
	}
}

func TestStateRuntimeNeverMergesAcrossAnOpOnTheSameKey(t *testing.T) {
	got := runEconomy(t, nil)
	want := []string{
		"/state/coins?add=1", "/state/coins?spend=2", "/state/coins?add=4",
		"/state/rod?add=1", "/state/buy?n=3", "/state/rod?add=1", "/state/buy",
	}
	u := urls(got.Order.Log)
	if len(u) != len(want) {
		t.Fatalf("order = %q, want %q", u, want)
	}
	for i := range want {
		if u[i] != want[i] {
			t.Fatalf("order = %q, want %q", u, want)
		}
	}
	for i := 1; i < len(got.Order.Log); i++ {
		if got.Order.Log[i].At < got.Order.Log[i-1].At {
			t.Errorf("request %d went before request %d", i, i-1)
		}
	}
}

func TestStateRuntimeTradeSendsCountOnlyAboveOne(t *testing.T) {
	got := runEconomy(t, nil)
	want := []string{"/state/buy?n=3", "/state/buy", "/state/buy"}
	if strings.Join(got.TradeCount, " ") != strings.Join(want, " ") {
		t.Errorf("trade urls = %q, want %q", got.TradeCount, want)
	}
}

func TestStateRuntimeRefusalResolvesWithoutTheBeacon(t *testing.T) {
	got := runEconomy(t, nil)
	if r := got.Refusal.Result; r.OK || r.Reason != "short" {
		t.Errorf("refused spend = %+v, want short", r)
	}
	if len(got.Refusal.Reports) != 0 {
		t.Errorf("a refusal reached the error beacon: %q", got.Refusal.Reports)
	}
}

func TestStateRuntimeLiveFollowsTheServerClock(t *testing.T) {
	got := runEconomy(t, nil).Live
	// The device clock is four million ms behind the server's mineAt; the
	// offset taken at load makes that irrelevant.
	if got.Start != 100 || got.Rod != 3 || got.Missing != 0 {
		t.Errorf("at load: coins %d rod %d missing %d, want 100, 3, 0",
			got.Start, got.Rod, got.Missing)
	}
	if got.Later != 110 {
		t.Errorf("after 2 s at 5 a second = %d, want 110", got.Later)
	}
	if got.Capped != MaxVisitorHolding {
		t.Errorf("near the cap = %d, want %d", got.Capped, int64(MaxVisitorHolding))
	}
	if got.NoRate != 50 {
		t.Errorf("a key without a rate = %d, want its count", got.NoRate)
	}
	if got.Rearmed != 13 {
		t.Errorf("after a new mineAt, 1.5 s at 2 a second from 10 = %d, want 13", got.Rearmed)
	}
	if got.MineAt == 0 {
		t.Errorf("bd.state.mineAt did not follow the push")
	}
}

func TestStateRuntimePriceMatchesTheGoCurve(t *testing.T) {
	cases := priceCases()
	got := runEconomy(t, cases)
	if len(got.Priced) != len(cases) {
		t.Fatalf("priced %d of %d cases", len(got.Priced), len(cases))
	}
	for i, c := range cases {
		want := RecipeTotal(c.Base, c.Growth, c.Held, min(c.N, 100))
		if got.Priced[i]["coins"] != want {
			t.Errorf("price(base %d, growth %v, held %d, n %d) = %d, Go says %d",
				c.Base, c.Growth, c.Held, c.N, got.Priced[i]["coins"], want)
		}
	}
	// The literal rows, so the reference itself cannot drift unnoticed.
	for i, want := range map[int]int64{3: 18, 4: 61, 5: 102400, 6: MaxVisitorHolding, 7: 4} {
		if got.Priced[i]["coins"] != want {
			t.Errorf("case %d = %d, want %d", i, got.Priced[i]["coins"], want)
		}
	}

	if f := got.Flat; f.Three["coins"] != 15 || f.Three["gem"] != 6 ||
		f.One["coins"] != 5 || f.One["gem"] != 2 || len(f.Unknown) != 0 ||
		f.Zero["coins"] != 0 || f.Zero["gem"] != 0 {
		t.Errorf("flat prices = %+v", f)
	}
	if got.PriceLive.Before["cookies"] != 15 {
		t.Errorf("first buy = %v, want 15", got.PriceLive.Before)
	}
}

// The recipes reach the runtime in the code-owned config, omitted when there
// are none, so a world without a shop carries nothing extra.
func TestJournalConfigCarriesRecipes(t *testing.T) {
	site := Site{StateSchema: `{"coins":{"op":"counter","scope":"visitor"},` +
		`"rod":{"op":"counter","scope":"visitor"},` +
		`"buy_rod":{"op":"recipe","cost":{"coins":15},"gain":{"rod":1},"growth":1.15},` +
		`"flat":{"op":"recipe","cost":{"coins":2},"gain":{"rod":1}}}`}
	var conf struct {
		Recipes map[string]struct {
			Cost   map[string]int64 `json:"cost"`
			Gain   map[string]int64 `json:"gain"`
			Growth float64          `json:"growth"`
		} `json:"recipes"`
	}
	if err := json.Unmarshal(journalConfig(site), &conf); err != nil {
		t.Fatal(err)
	}
	buy := conf.Recipes["buy_rod"]
	grows := buy.Cost["coins"] == 15 && buy.Gain["rod"] == 1 && buy.Growth == 1.15
	if len(conf.Recipes) != 2 || !grows || conf.Recipes["flat"].Growth != 0 {
		t.Errorf("recipes = %+v", conf.Recipes)
	}
	if strings.Contains(string(journalConfig(Site{})), "recipes") {
		t.Errorf("a world without recipes carries a recipes key: %s", journalConfig(Site{}))
	}
}
