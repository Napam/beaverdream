package handlers_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

const economySchema = `{
	"cash": {"op": "counter", "scope": "visitor", "earn": {"drill": 2, "mine": 5}},
	"drill": {"op": "counter", "scope": "visitor"},
	"mine": {"op": "counter", "scope": "visitor"},
	"buy_drill": {"op": "recipe", "cost": {"cash": 3600}, "gain": {"drill": 1}},
	"buy_mega": {"op": "recipe", "cost": {"cash": 1000000}, "gain": {"mine": 1}}
}`

func giveHolding(t *testing.T, q *sqlc.Queries, visitor, key string, amount int64, at time.Time) {
	t.Helper()
	if err := q.UpsertHolding(context.Background(), sqlc.UpsertHoldingParams{
		Visitor: visitor, Key: key, Amount: amount, Name: visitor,
		SettledAt: at.UTC().Format("2006-01-02T15:04:05.000Z"),
	}); err != nil {
		t.Fatalf("hold %s: %v", key, err)
	}
}

func bump(t *testing.T, q *sqlc.Queries, version int64, kind, key string, n int) {
	t.Helper()
	for range n {
		if err := q.BumpVersionStat(context.Background(), sqlc.BumpVersionStatParams{
			VersionID: version, Kind: kind, Key: key,
		}); err != nil {
			t.Fatalf("bump: %v", err)
		}
	}
}

func economyWorld(
	t *testing.T,
) (play func() *webmaster.PlayReport, q *sqlc.Queries, clock *fakeClock, version int64) {
	t.Helper()
	h, q := setup(t)
	clock = newClock(h)
	site := declareState(t, q, economySchema)
	// Rates: a = 2*10 + 5*2 = 30/s, b = 2*1 = 2/s, c = 5*100 = 500/s.
	giveHolding(t, q, "a", "drill", 10, clock.at)
	giveHolding(t, q, "a", "mine", 2, clock.at)
	giveHolding(t, q, "b", "drill", 1, clock.at)
	giveHolding(t, q, "c", "mine", 100, clock.at)
	for _, v := range []string{"a", "b", "c", "d"} {
		if err := q.AddVersionVisitor(context.Background(), sqlc.AddVersionVisitorParams{
			VersionID: site.ID, Visitor: v,
		}); err != nil {
			t.Fatalf("visitor: %v", err)
		}
	}
	bump(t, q, site.ID, "load", "", 1)
	return func() *webmaster.PlayReport {
		cur, err := q.CurrentSite(context.Background())
		if err != nil {
			t.Fatalf("current: %v", err)
		}
		return h.VersionPlayForTest(context.Background(), cur)
	}, q, clock, site.ID
}

func TestPlayReportEconomyRatesAndTimeToAfford(t *testing.T) {
	play, _, _, _ := economyWorld(t)
	report := play()
	if len(report.Economy) != 1 {
		t.Fatalf("economy entries = %+v, want one for cash", report.Economy)
	}
	e := report.Economy[0]
	if e.Key != "cash" || e.Holders != 3 || e.TopRate != 500 || e.MedianRate != 30 {
		t.Fatalf("economy = %+v, want cash, 3 holders, top 500, median 30", e)
	}
	if len(e.Recipes) != 2 {
		t.Fatalf("recipes = %+v", e.Recipes)
	}
	cheap, mega := e.Recipes[0], e.Recipes[1]
	if cheap.Key != "buy_drill" || cheap.TopSecs != 8 || cheap.MedianSecs != 120 {
		t.Errorf("cheap recipe = %+v, want 8s top and 120s median", cheap)
	}
	if mega.Key != "buy_mega" || mega.TopSecs != 2000 || mega.MedianSecs != 33334 {
		t.Errorf("mega recipe = %+v, want 2000s top and 33334s median", mega)
	}
	if !cheap.NeverBought || !mega.NeverBought {
		t.Errorf("recipes bought nowhere were not flagged: %+v", e.Recipes)
	}
	// The default window is 8h: 120s fits, 33334s (9h) does not.
	if cheap.OutOfWindow || !mega.OutOfWindow {
		t.Errorf("window flags wrong: %+v", e.Recipes)
	}
	if e.DoubleEarn {
		t.Errorf("no adds, yet flagged double earn: %+v", e)
	}
}

func TestPlayReportEconomyFlagsBoughtUnreachableAndDoubleEarn(t *testing.T) {
	play, q, clock, version := economyWorld(t)
	bump(t, q, version, "state", "buy_drill", 4)
	bump(t, q, version, "state", "cash", 100)
	clock.advance(10 * time.Minute)

	e := play().Economy[0]
	if e.Recipes[0].Bought != 4 || e.Recipes[0].NeverBought {
		t.Errorf("buy_drill = %+v, want 4 bought", e.Recipes[0])
	}
	if !e.Recipes[1].NeverBought {
		t.Errorf("buy_mega was bought nowhere: %+v", e.Recipes[1])
	}
	// 100 adds over a version about 10 minutes old.
	if e.AddsPerMin < 9.9 || e.AddsPerMin > 10.1 || !e.DoubleEarn {
		t.Errorf("adds/min = %v, flag %v, want ~10 and flagged", e.AddsPerMin, e.DoubleEarn)
	}
}

func TestPlayReportEconomyNeedsEarnAndHolders(t *testing.T) {
	h, q := setup(t)
	newClock(h)
	site := declareState(t, q, `{"coins":{"op":"counter","scope":"visitor"}}`)
	giveHolding(t, q, "a", "coins", 5, time.Now())
	if err := q.AddVersionVisitor(context.Background(), sqlc.AddVersionVisitorParams{
		VersionID: site.ID, Visitor: "a",
	}); err != nil {
		t.Fatalf("visitor: %v", err)
	}
	bump(t, q, site.ID, "state", "coins", 1)
	if got := h.VersionPlayForTest(context.Background(), site); len(got.Economy) != 0 {
		t.Errorf("a counter with no earn got an economy: %+v", got.Economy)
	}

	earn := declareState(t, q, economySchema)
	if err := q.AddVersionVisitor(context.Background(), sqlc.AddVersionVisitorParams{
		VersionID: earn.ID, Visitor: "a",
	}); err != nil {
		t.Fatalf("visitor: %v", err)
	}
	bump(t, q, earn.ID, "load", "", 1)
	if got := h.VersionPlayForTest(context.Background(), earn); len(got.Economy) != 0 {
		t.Errorf("an earn key nobody holds got an economy: %+v", got.Economy)
	}
}

func TestPlayReportEconomyIsLastAndCapped(t *testing.T) {
	report := &webmaster.PlayReport{
		Version: 1, Visitors: 3,
		Counters: []webmaster.PlayCounter{
			{Kind: "load", N: 5},
			{Kind: "journal", Key: "moves", N: 3},
			{Kind: "state", Key: "cash", N: 2},
			{Kind: "alert", Key: "TypeError: x", N: 1},
		},
	}
	for i := range 12 {
		report.Economy = append(report.Economy, webmaster.PlayEconomy{
			Key: string(rune('a'+i)) + "cash", Holders: 7, TopRate: 4242, MedianRate: 17,
		})
	}
	out := webmaster.RenderPlay(report)
	lines := strings.Split(out, "\n")
	if len(lines) > 10 {
		t.Fatalf("report has %d lines, cap is 10:\n%s", len(lines), out)
	}
	if !strings.Contains(out, "4,242") || !strings.Contains(out, "acash") {
		t.Errorf("economy lines were dropped before the others:\n%s", out)
	}
	if strings.Contains(out, "TypeError") || strings.Contains(out, "moves") {
		t.Errorf("other lines should have been dropped first:\n%s", out)
	}
}
