package handlers

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/Napam/beaverdream/lib/webmaster"
)

// loadAllHoldings reads every holding row, grouped by visitor.
func (h *Handlers) loadAllHoldings(ctx context.Context) (map[string]map[string]holdingRow, error) {
	rows, err := h.db.QueryContext(ctx,
		`SELECT visitor, key, amount, settled_at FROM state_holdings`)
	if err != nil {
		return nil, fmt.Errorf("load holdings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	byVisitor := make(map[string]map[string]holdingRow)
	for rows.Next() {
		var visitor, key string
		var row holdingRow
		if err := rows.Scan(&visitor, &key, &row.amount, &row.settledAt); err != nil {
			return nil, fmt.Errorf("read holdings: %w", err)
		}
		if byVisitor[visitor] == nil {
			byVisitor[visitor] = make(map[string]holdingRow)
		}
		byVisitor[visitor][key] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read holdings: %w", err)
	}
	return byVisitor, nil
}

// playEconomy builds the economy entries of the report: one per visitor
// counter with earn. adds is the page's own state ops by key on this version
// (recipe buys included), age the version's age.
func playEconomy(
	schema map[string]webmaster.StateKey,
	byVisitor map[string]map[string]holdingRow,
	adds map[string]int64,
	age time.Duration,
	visitors int64,
) []webmaster.PlayEconomy {
	var out []webmaster.PlayEconomy
	minutes := max(age.Minutes(), 1)
	for _, key := range visitorKeys(schema) {
		def := schema[key]
		if len(def.Earn) == 0 {
			continue
		}
		var rates []int64
		for _, rows := range byVisitor {
			held := rows[key].amount > 0
			for producer := range def.Earn {
				held = held || rows[producer].amount > 0
			}
			if held {
				rates = append(rates, earnRate(def, rows))
			}
		}
		if len(rates) == 0 {
			continue
		}
		sort.Slice(rates, func(i, j int) bool { return rates[i] < rates[j] })
		item := webmaster.PlayEconomy{
			Key:        key,
			Holders:    len(rates),
			TopRate:    rates[len(rates)-1],
			MedianRate: rates[len(rates)/2],
			AddsPerMin: float64(adds[key]) / minutes,
		}
		item.DoubleEarn = item.AddsPerMin > webmaster.EconomyAddsPerMinFlag
		window := int64(def.EarnWindowHours()) * 3600

		for _, recipe := range sortedRecipes(schema, key) {
			price := schema[recipe].Cost[key]
			r := webmaster.PlayRecipe{
				Key:        recipe,
				Price:      price,
				TopSecs:    secsToAfford(price, item.TopRate),
				MedianSecs: secsToAfford(price, item.MedianRate),
				Bought:     adds[recipe],
			}
			r.NeverBought = r.Bought == 0 && visitors > 0
			r.OutOfWindow = r.MedianSecs < 0 || r.MedianSecs > window
			item.Recipes = append(item.Recipes, r)
		}
		out = append(out, item)
	}
	return out
}

// sortedRecipes names the recipes that cost key, cheapest first.
func sortedRecipes(schema map[string]webmaster.StateKey, key string) []string {
	var names []string
	for name, def := range schema {
		if def.Op == "recipe" && def.Cost[key] > 0 {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := schema[names[i]].Cost[key], schema[names[j]].Cost[key]
		if a != b {
			return a < b
		}
		return names[i] < names[j]
	})
	return names
}

// secsToAfford is whole seconds to earn price at rate per second, or
// webmaster.SecsNever at a rate of 0.
func secsToAfford(price, rate int64) int64 {
	if rate <= 0 {
		return webmaster.SecsNever
	}
	return (price + rate - 1) / rate
}
