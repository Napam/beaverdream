package handlers

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// opEarn is the state_ops op of passive income paid into a holding.
const opEarn = "earn"

// holdingRow is what one visitor's holding row stores: the settled amount and
// the time its income was paid up to. An empty settledAt reads as "now".
type holdingRow struct {
	amount    int64
	settledAt string
}

// accrual is the income one earn key has not been paid yet.
type accrual struct {
	// gain is whole units owed at the read time, already clamped.
	gain int64
	// rate is whole units per second the visitor earns right now. It is 0 when
	// the holding is at its cap, since nothing more arrives.
	rate int64
	// settled is where settled_at moves when the gain is paid. It advances
	// by whole seconds only, so a fraction of a second is never lost to a
	// frequent op. It jumps to now when the window or the cap swallowed time.
	settled time.Time
	// hasRow tells settle whether the holding row exists.
	hasRow bool
}

// mulSat is a*b for non-negative values, saturating at the int64 ceiling.
func mulSat(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

// earnRate is the whole units per second a visitor's producers make of one
// key, from the settled amounts they hold now.
func earnRate(def webmaster.StateKey, rows map[string]holdingRow) int64 {
	var rate int64
	for producer, per := range def.Earn {
		term := mulSat(rows[producer].amount, per)
		if rate > math.MaxInt64-term {
			return math.MaxInt64
		}
		rate += term
	}
	return rate
}

// accruals computes the unpaid income of every earn key in the schema from
// one visitor's rows. It is the one formula behind settle and the effective
// reads. A key with no row has no start time, so it accrues nothing.
func accruals(
	schema map[string]webmaster.StateKey,
	rows map[string]holdingRow,
	now time.Time,
) map[string]accrual {
	out := make(map[string]accrual)
	for _, key := range visitorKeys(schema) {
		def := schema[key]
		if len(def.Earn) == 0 {
			continue
		}
		row, hasRow := rows[key]
		acc := accrual{hasRow: hasRow, settled: now}
		rate := earnRate(def, rows)
		headroom := max(def.HoldingCap()-row.amount, 0)
		start, ok := parseSettled(row.settledAt)
		if !hasRow || !ok || rate == 0 {
			out[key] = acc
			continue
		}
		elapsed := max(int64(now.Sub(start)/time.Second), 0)
		window := int64(def.EarnWindowHours()) * 3600
		acc.settled = start.Add(time.Duration(elapsed) * time.Second)
		earning := headroom > 0
		if elapsed > window {
			elapsed, acc.settled, earning = window, now, false
		}
		acc.gain = mulSat(rate, elapsed)
		if acc.gain > headroom {
			acc.gain, acc.settled, earning = headroom, now, false
		}
		if earning {
			acc.rate = rate
		}
		out[key] = acc
	}
	return out
}

func parseSettled(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(sqliteTime, s)
	return at, err == nil
}

// effective is the amount a visitor holds including income not yet written.
func effective(rows map[string]holdingRow, accs map[string]accrual) map[string]int64 {
	out := make(map[string]int64, len(rows))
	for key, row := range rows {
		out[key] = row.amount + accs[key].gain
	}
	return out
}

// loadRows reads one visitor's holding rows.
func loadRows(ctx context.Context, q *sqlc.Queries, visitor string) (map[string]holdingRow, error) {
	list, err := q.ListVisitorHoldings(ctx, visitor)
	if err != nil {
		return nil, fmt.Errorf("load visitor holdings: %w", err)
	}
	rows := make(map[string]holdingRow, len(list))
	for _, row := range list {
		rows[row.Key] = holdingRow{row.Amount, row.SettledAt}
	}
	return rows, nil
}

// settle pays a visitor's earn keys up to now inside the caller's
// transaction: the gain goes into the holding, an earn op row records it, and
// settled_at moves. A key with no row gets an empty one starting now, so the
// income of a producer bought in this very op counts from its purchase. It
// returns the visitor's rows as they are after.
func settle(
	ctx context.Context,
	q *sqlc.Queries,
	schema map[string]webmaster.StateKey,
	visitor, author string,
	now time.Time,
) (map[string]holdingRow, error) {
	rows, err := loadRows(ctx, q, visitor)
	if err != nil {
		return nil, err
	}
	accs := accruals(schema, rows, now)
	keys := make([]string, 0, len(accs))
	for key := range accs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		acc := accs[key]
		row := rows[key]
		settledAt := acc.settled.UTC().Format(sqliteTime)
		if acc.hasRow && acc.gain == 0 && settledAt == row.settledAt {
			continue
		}
		row.amount += acc.gain
		row.settledAt = settledAt
		if err := q.UpsertHolding(ctx, sqlc.UpsertHoldingParams{
			Visitor: visitor, Key: key, Amount: row.amount, Name: author, SettledAt: settledAt,
		}); err != nil {
			return nil, fmt.Errorf("settle holding: %w", err)
		}
		rows[key] = row
		if acc.gain == 0 {
			continue
		}
		id, err := q.InsertStateOp(ctx, sqlc.InsertStateOpParams{
			Visitor: visitor, Name: author, Op: opEarn, Source: key, Key: key, Delta: acc.gain,
		})
		if err != nil {
			return nil, fmt.Errorf("write earn op: %w", err)
		}
		if err := q.SetStateOpID(ctx, sqlc.SetStateOpIDParams{OpID: id, ID: id}); err != nil {
			return nil, fmt.Errorf("write earn op id: %w", err)
		}
	}
	return rows, nil
}

// visitorView is what a page shows of one visitor: effective holdings and the
// per-second rates of their earn keys.
type visitorView struct {
	mine  map[string]int64
	rates map[string]int64
}

// viewOf builds the visitor view from rows at now: every declared visitor
// counter, 0 when held none. Rates leave out keys earning nothing.
func viewOf(
	schema map[string]webmaster.StateKey,
	rows map[string]holdingRow,
	now time.Time,
) visitorView {
	accs := accruals(schema, rows, now)
	held := effective(rows, accs)
	view := visitorView{mine: make(map[string]int64), rates: make(map[string]int64)}
	for _, key := range visitorKeys(schema) {
		view.mine[key] = held[key]
		if rate := accs[key].rate; rate > 0 {
			view.rates[key] = rate
		}
	}
	return view
}

// earnTops is the top holders of the earn keys, ranked by effective amount.
// It reads every holding row and groups them by visitor, which a toy world's
// holder count allows; the caller caches it for a second.
func (h *Handlers) earnTops(
	ctx context.Context,
	schema map[string]webmaster.StateKey,
	now time.Time,
) (map[string][]holderRow, error) {
	var earnKeys []string
	for _, key := range visitorKeys(schema) {
		if len(schema[key].Earn) > 0 {
			earnKeys = append(earnKeys, key)
		}
	}
	if len(earnKeys) == 0 {
		return nil, nil
	}
	rows, err := h.db.QueryContext(ctx,
		`SELECT visitor, key, amount, name, settled_at FROM state_holdings`)
	if err != nil {
		return nil, fmt.Errorf("load earn holdings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	byVisitor := make(map[string]map[string]holdingRow)
	names := make(map[string]string)
	for rows.Next() {
		var visitor, key, name string
		var row holdingRow
		if err := rows.Scan(&visitor, &key, &row.amount, &name, &row.settledAt); err != nil {
			return nil, fmt.Errorf("read earn holdings: %w", err)
		}
		if byVisitor[visitor] == nil {
			byVisitor[visitor] = make(map[string]holdingRow)
		}
		byVisitor[visitor][key] = row
		names[visitor] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read earn holdings: %w", err)
	}
	tops := make(map[string][]holderRow, len(earnKeys))
	for _, key := range earnKeys {
		tops[key] = []holderRow{}
	}
	for visitor, held := range byVisitor {
		got := effective(held, accruals(schema, held, now))
		for _, key := range earnKeys {
			if got[key] > 0 {
				tops[key] = append(tops[key], holderRow{visitor, names[visitor], got[key]})
			}
		}
	}
	for key, list := range tops {
		sort.Slice(list, func(i, j int) bool {
			if list[i].amount != list[j].amount {
				return list[i].amount > list[j].amount
			}
			return list[i].visitor < list[j].visitor
		})
		tops[key] = list[:min(len(list), topHoldingsPerKey)]
	}
	return tops, nil
}
