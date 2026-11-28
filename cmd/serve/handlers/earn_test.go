package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// fakeClock is the handlers' clock in an income test: time only moves when the
// test says so.
type fakeClock struct {
	mu sync.Mutex
	at time.Time
}

func newClock(h *handlers.Handlers) *fakeClock {
	c := &fakeClock{at: time.Now().UTC().Truncate(time.Second)}
	h.SetClockForTest(func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.at
	})
	return c
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// earnSchema has a cash counter fed by two producers, an idle counter whose
// add answers with a fresh $mine, and a flat recipe for the first producer.
const earnSchema = `{
	"cash": {"op": "counter", "scope": "visitor", "earn": {"drill": 2, "mine": 5}},
	"drill": {"op": "counter", "scope": "visitor"},
	"mine": {"op": "counter", "scope": "visitor"},
	"idle": {"op": "counter", "scope": "visitor"},
	"buy_drill": {"op": "recipe", "cost": {"cash": 10}, "gain": {"drill": 1}}
}`

// probe reads what the visitor holds now, through an op that moves nothing
// that matters.
func probe(t *testing.T, h *handlers.Handlers, visitor string) opResult {
	t.Helper()
	return wantOp(t, h, "/state/idle?add=1", visitor, "")
}

func TestEarnPaysEveryProducerFromTheDeclaredRates(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	declareState(t, queries, earnSchema)

	wantOp(t, h, "/state/drill?add=3", visitorA, "")
	wantOp(t, h, "/state/mine?add=1", visitorA, "")
	clock.advance(10 * time.Second)
	got := probe(t, h, visitorA)
	if want := int64((3*2 + 1*5) * 10); got.Mine["cash"] != want {
		t.Fatalf("cash after 10s = %d, want %d", got.Mine["cash"], want)
	}

	ops, err := queries.ListVisitorOps(context.Background(), sqlc.ListVisitorOpsParams{
		Visitor: visitorA, Limit: 50,
	})
	if err != nil {
		t.Fatalf("list ops: %v", err)
	}
	var earned int64
	for _, op := range ops {
		if op.Op == "earn" {
			earned += op.Delta
		}
	}
	if earned != 110 {
		t.Fatalf("earn ops sum to %d, want 110", earned)
	}

	// Another second adds another second of income, not the same ten again.
	clock.advance(time.Second)
	if got := probe(t, h, visitorA); got.Mine["cash"] != 121 {
		t.Fatalf("cash after 11s = %d, want 121", got.Mine["cash"])
	}
}

func TestBuyingAProducerPaysTheOldRateFirst(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	declareState(t, queries, earnSchema)

	wantOp(t, h, "/state/drill?add=1", visitorA, "")
	clock.advance(10 * time.Second)
	// 10 s at 2/s is 20 cash. The buy costs 10 and leaves 2 drills.
	got := wantOp(t, h, "/state/buy_drill", visitorA, "")
	if got.Mine["cash"] != 10 || got.Mine["drill"] != 2 {
		t.Fatalf("after the buy = %v, want 10 cash and 2 drills", got.Mine)
	}
	clock.advance(10 * time.Second)
	if got := probe(t, h, visitorA); got.Mine["cash"] != 10+40 {
		t.Fatalf("cash 10 s after the buy = %d, want 50", got.Mine["cash"])
	}
}

func TestEarnWindowCapsAnAbsentVisitor(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	declareState(t, queries, `{
		"cash": {"op": "counter", "scope": "visitor", "earn": {"drill": 1}, "earn_hours": 2},
		"drill": {"op": "counter", "scope": "visitor"},
		"idle": {"op": "counter", "scope": "visitor"}
	}`)
	wantOp(t, h, "/state/drill?add=1", visitorA, "")
	clock.advance(30 * time.Hour)
	if got := probe(t, h, visitorA); got.Mine["cash"] != 2*3600 {
		t.Fatalf("cash after 30 h away = %d, want 2 hours of income", got.Mine["cash"])
	}
	// The window is spent: the next hour pays an hour.
	clock.advance(time.Hour)
	if got := probe(t, h, visitorA); got.Mine["cash"] != 3*3600 {
		t.Fatalf("cash an hour later = %d, want %d", got.Mine["cash"], 3*3600)
	}
}

func TestEarnStopsAtTheHoldingCap(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	declareState(t, queries, `{
		"cash": {"op": "counter", "scope": "visitor", "max": 50, "earn": {"drill": 1}},
		"drill": {"op": "counter", "scope": "visitor"},
		"idle": {"op": "counter", "scope": "visitor"}
	}`)
	wantOp(t, h, "/state/drill?add=1", visitorA, "")
	clock.advance(100 * time.Second)
	if got := probe(t, h, visitorA); got.Mine["cash"] != 50 {
		t.Fatalf("cash = %d, want the cap 50", got.Mine["cash"])
	}
	// Nothing banked behind the cap: spend, wait one second, one second paid.
	wantOp(t, h, "/state/cash?spend=50", visitorA, "")
	clock.advance(time.Second)
	if got := probe(t, h, visitorA); got.Mine["cash"] != 1 {
		t.Fatalf("cash a second after spending = %d, want 1", got.Mine["cash"])
	}
}

func TestEarnDoesNotUseUpThePerHourBudget(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	declareState(t, queries, `{
		"cash": {"op": "counter", "scope": "visitor", "per_hour": 100, "earn": {"drill": 1}},
		"drill": {"op": "counter", "scope": "visitor"},
		"idle": {"op": "counter", "scope": "visitor"}
	}`)
	wantOp(t, h, "/state/drill?add=1", visitorA, "")
	clock.advance(300 * time.Second)
	wantOp(t, h, "/state/cash?add=100", visitorA, "")
	wantOp(t, h, "/state/cash?add=1", visitorA, "cap")
	got := probe(t, h, visitorA)
	if got.Mine["cash"] != 400 {
		t.Fatalf("cash = %d, want 300 earned and 100 added, spent none", got.Mine["cash"])
	}
}

// The page reads income without a write: both reads agree with the clock and
// the stored rows stay as the last op left them.
func TestReadsCountIncomeAndWriteNothing(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	declareState(t, queries, earnSchema)
	ctx := context.Background()

	wantOp(t, h, "/state/cash?add=100", visitorA, "")
	wantOp(t, h, "/state/drill?add=5", visitorB, "")
	wantOp(t, h, "/state/cash?add=1", visitorB, "")
	clock.advance(100 * time.Second)

	before, err := queries.GetHolding(ctx, sqlc.GetHoldingParams{Visitor: visitorB, Key: "cash"})
	if err != nil {
		t.Fatalf("read holding: %v", err)
	}

	conf := renderConfig(t, h, visitorB)
	if conf.Mine["cash"] != 1+10*100 {
		t.Fatalf("$mine cash = %d, want 1001", conf.Mine["cash"])
	}
	if conf.Rates["cash"] != 10 || len(conf.Rates) != 1 {
		t.Fatalf("$rates = %v, want only cash at 10", conf.Rates)
	}
	if want := clock.at.UnixMilli(); conf.MineAt != want {
		t.Fatalf("$mineAt = %d, want %d", conf.MineAt, want)
	}
	top := conf.Tops["cash"]
	if len(top) != 2 || top[0].Amount != 1001 || top[1].Amount != 100 {
		t.Fatalf("tops = %+v, want B's earned 1001 above A's 100", top)
	}
	// A reads the same moment: no producers, no rate.
	if other := renderConfig(t, h, visitorA); len(other.Rates) != 0 || other.Mine["cash"] != 100 {
		t.Fatalf("visitor A sees %v and %v", other.Mine, other.Rates)
	}

	after, err := queries.GetHolding(ctx, sqlc.GetHoldingParams{Visitor: visitorB, Key: "cash"})
	if err != nil {
		t.Fatalf("read holding: %v", err)
	}
	if after != before {
		t.Fatalf("a read changed the row: %+v then %+v", before, after)
	}
}

type renderedConfig struct {
	Mine   map[string]int64       `json:"mine"`
	MineAt int64                  `json:"mineAt"`
	Rates  map[string]int64       `json:"rates"`
	Tops   map[string][]topRecord `json:"tops"`
}

func renderConfig(t *testing.T, h *handlers.Handlers, visitor string) renderedConfig {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = handlers.WithTestPrincipal(req, visitor, "dave", false, true)
	rec := httptest.NewRecorder()
	h.Index(rec, req)
	_, rest, _ := strings.Cut(rec.Body.String(), `<script type="application/json" id="bd-journal">`)
	raw, _, _ := strings.Cut(rest, `</script>`)
	var conf renderedConfig
	if err := json.Unmarshal([]byte(raw), &conf); err != nil {
		t.Fatalf("read the runtime config %q: %v", raw, err)
	}
	return conf
}

func TestLiveStreamPushesRatesAndTheirTime(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	clock := newClock(h)
	site := declareState(t, queries, earnSchema)
	wantOp(t, h, "/state/drill?add=3", visitorA, "")
	clock.advance(time.Second)

	signals, _ := json.Marshal(map[string]cursor{"_bd": {Version: site.ID}})
	client := openSSE(t, h.Live, "/live?datastar="+url.QueryEscape(string(signals)),
		func(next http.Handler) http.Handler {
			return handlers.AuthForTest(h, next, visitorA, "dave", false)
		},
		func(req *http.Request) *http.Request {
			req.Header.Set("Datastar-Request", "true")
			return req
		})
	client.next(t, []string{`"rates":{"cash":6}`, `"mineAt":`, `"cash":6`})
}

// A recipe with growth and n is the sum of RecipeTotal, and a request that
// cannot be paid in full changes nothing.
func TestTradeCountFollowsGrowthAndIsAllOrNothing(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	declareState(t, queries, `{
		"cash": {"op": "counter", "scope": "visitor"},
		"farm": {"op": "counter", "scope": "visitor", "max": 20},
		"buy_farm": {"op": "recipe", "cost": {"cash": 10}, "gain": {"farm": 1}, "growth": 1.5}
	}`)
	wantOp(t, h, "/state/cash?add=1000", visitorA, "")
	wantOp(t, h, "/state/farm?add=2", visitorA, "")

	cost := webmaster.RecipeTotal(10, 1.5, 2, 3)
	got := wantOp(t, h, "/state/buy_farm?n=3", visitorA, "")
	if got.Mine["farm"] != 5 || got.Mine["cash"] != 1000-cost {
		t.Fatalf("after n=3: %v, want 5 farms and %d cash", got.Mine, 1000-cost)
	}
	// The default is one, priced at the 5 farms now held.
	one := webmaster.RecipePrice(10, 1.5, 5)
	got = wantOp(t, h, "/state/buy_farm", visitorA, "")
	if got.Mine["farm"] != 6 || got.Mine["cash"] != 1000-cost-one {
		t.Fatalf("after one more: %v", got.Mine)
	}

	rest := 1000 - cost - one
	wantOp(t, h, "/state/buy_farm?n=40", visitorA, "short")
	wantOp(t, h, "/state/buy_farm?n=15", visitorA, "short")
	// Money is there for 100 farms of nothing: the max says no, and so nothing moves.
	wantOp(t, h, "/state/cash?add=1000000000", visitorA, "")
	wantOp(t, h, "/state/buy_farm?n=15", visitorA, "full")
	for _, bad := range []string{"0", "101", "-1", "1.5", "two", "1e2"} {
		wantOp(t, h, "/state/buy_farm?n="+bad, visitorA, "bad")
	}
	got = rowsOf(t, queries)
	if got.Mine["farm"] != 6 || got.Mine["cash"] != rest+1_000_000_000 {
		t.Fatalf("refused trades moved something: %v", got.Mine)
	}
}

// rowsOf reads visitor A's rows straight from the table.
func rowsOf(t *testing.T, queries *sqlc.Queries) opResult {
	t.Helper()
	rows, err := queries.ListVisitorHoldings(context.Background(), visitorA)
	if err != nil {
		t.Fatalf("list holdings: %v", err)
	}
	mine := make(map[string]int64)
	for _, row := range rows {
		mine[row.Key] = row.Amount
	}
	return opResult{OK: true, Mine: mine}
}

func TestFlatTradeCountIsTheCostTimesN(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	declareState(t, queries, walletSchema+"")
	wantOp(t, h, "/state/coins?add=90", visitorA, "")
	wantOp(t, h, "/state/buy_rod?n=3", visitorA, "full")
	got := wantOp(t, h, "/state/buy_rod?n=2", visitorA, "")
	if got.Mine["coins"] != 30 || got.Mine["rod"] != 2 {
		t.Fatalf("after n=2 = %v, want 30 coins and 2 rods", got.Mine)
	}
}

// An idle game's economy: no hour budget, many small adds, a price far above
// the old one million ceiling. None of it is a cap refusal.
func TestIdleEconomyPastTheOldCeilingGetsNoCap(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	declareState(t, queries, `{
		"cash": {"op": "counter", "scope": "visitor"},
		"plant": {"op": "counter", "scope": "visitor"},
		"buy_plant": {"op": "recipe", "cost": {"cash": 5000000}, "gain": {"plant": 1}, "growth": 1.1}
	}`)
	for range 300 {
		wantOp(t, h, "/state/cash?add=50000", visitorA, "")
	}
	wantOp(t, h, "/state/cash?add=500000", visitorA, "")
	got := wantOp(t, h, "/state/buy_plant", visitorA, "")
	if got.Mine["plant"] != 1 || got.Mine["cash"] != 300*50000+500000-5000000 {
		t.Fatalf("after the buy = %v", got.Mine)
	}
}
