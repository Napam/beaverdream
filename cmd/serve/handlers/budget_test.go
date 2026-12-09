//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// A successful post charges the turn to its author after the world commit.
func TestUsageIsChargedAfterACommittedTurn(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit charge me"}})
	waitFor(t, "the turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		return err == nil && len(turns) == 1 && turns[0].Status != "running"
	})
	used, global, err := h.RegistryForTest().UsageOn(ctx, "dave", time.Now().UTC())
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if used <= 0 || global < used {
		t.Fatalf("usage = %d, global = %d, want a charged row", used, global)
	}
	rows, err := usageRows(t, h, "dave")
	if err != nil {
		t.Fatalf("usage rows: %v", err)
	}
	if len(rows) != 1 || rows[0].worldID != h.WorldForTest().ID || rows[0].turnID <= 0 {
		t.Fatalf("usage rows = %+v", rows)
	}
}

// A batch charges each distinct identity once, even when two posts share an
// author, and the world id qualifies every row.
func TestBatchUsageSplitsDistinctIdentityIDs(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	first, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Author: "id-a", Body: "one"})
	if err != nil {
		t.Fatalf("post a: %v", err)
	}
	second, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Author: "id-b", Body: "two"})
	if err != nil {
		t.Fatalf("post b: %v", err)
	}
	third, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Author: "id-a", Body: "three"})
	if err != nil {
		t.Fatalf("post a again: %v", err)
	}
	h.HoldPost(sqlc.Post(first))
	h.HoldPost(sqlc.Post(second))
	h.HoldPost(sqlc.Post(third))
	h.RunPending()

	a, _, err := h.RegistryForTest().UsageOn(ctx, "id-a", time.Now().UTC())
	if err != nil {
		t.Fatalf("usage a: %v", err)
	}
	b, global, err := h.RegistryForTest().UsageOn(ctx, "id-b", time.Now().UTC())
	if err != nil {
		t.Fatalf("usage b: %v", err)
	}
	if a <= 0 || b <= 0 {
		t.Fatalf("batch usage a=%d b=%d, want both charged", a, b)
	}
	if global != a+b {
		t.Errorf("global = %d, want the sum of the two rows %d", global, a+b)
	}
	for _, id := range []string{"id-a", "id-b"} {
		rows, err := usageRows(t, h, id)
		if err != nil {
			t.Fatalf("rows %s: %v", id, err)
		}
		if len(rows) != 1 || rows[0].worldID != h.WorldForTest().ID {
			t.Errorf("%s rows = %+v", id, rows)
		}
	}
}

// A budget refusal answers 429 reason budget and stores nothing.
func TestBudgetRefusalStoresNothing(t *testing.T) {
	h, queries := setup(t)
	h.SetBudgetForTest(registry.Budget{Identity: 1, Global: 1000})
	ctx := context.Background()
	if err := h.RegistryForTest().RecordUsage(ctx, "dave", h.WorldForTest().ID, 1, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	before, _ := queries.CurrentSite(ctx)
	rec := postForm(t, h.CreatePost, "/posts", url.Values{"body": {"too late"}})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if posts, _ := queries.ListPosts(ctx); len(posts) != 0 {
		t.Errorf("refused post was stored: %+v", posts)
	}
	after, _ := queries.CurrentSite(ctx)
	if after.ID != before.ID {
		t.Errorf("refused post wrote version %d", after.ID)
	}
	if turns, _ := queries.ListChangesets(ctx, 10); len(turns) != 0 {
		t.Errorf("refused post started a turn")
	}
}

type usageRow struct {
	worldID string
	turnID  int64
	tokens  int64
}

func usageRows(t *testing.T, h *handlers.Handlers, identityID string) ([]usageRow, error) {
	t.Helper()
	rows, err := h.RegistryForTest().DB().QueryContext(context.Background(),
		`SELECT world_id, turn_id, tokens FROM usage WHERE identity_id = ? ORDER BY created_at`,
		identityID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []usageRow
	for rows.Next() {
		var row usageRow
		if err := rows.Scan(&row.worldID, &row.turnID, &row.tokens); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// An admin retry is exempt; a post retry is a new turn and is charged once.
func TestRetryChargingPolicy(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	// Admin instruction retry: no usage row.
	adminTurn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{
		Kind: webmaster.TurnChangeset, Author: "admin", Body: "mockedit admin retry",
	})
	if err != nil {
		t.Fatalf("start admin turn: %v", err)
	}
	if err := queries.FailTurn(
		ctx,
		sqlc.FailTurnParams{ErrorText: "failed", ID: adminTurn.ID},
	); err != nil {
		t.Fatalf("fail admin turn: %v", err)
	}
	id := strconv.FormatInt(adminTurn.ID, 10)
	if rec := postAdminAt(t, h.RetryTurn, "/admin/retry/"+id, id); rec.Code != http.StatusOK {
		t.Fatalf("admin retry: status = %d", rec.Code)
	}
	if used, _, _ := h.RegistryForTest().UsageOn(ctx, "admin", time.Now().UTC()); used != 0 {
		t.Errorf("admin retry charged %d tokens", used)
	}

	// Post retry: the posts are read back from the turn and charged once.
	post, err := queries.CreatePost(
		ctx,
		sqlc.CreatePostParams{Author: "id-post", Body: "mockedit retry me"},
	)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	postTurn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{
		Kind: webmaster.TurnChangeset, Author: "id-post",
	})
	if err != nil {
		t.Fatalf("start post turn: %v", err)
	}
	addTriggers(t, queries, postTurn.ID, post.ID)
	if err := queries.FailTurn(
		ctx,
		sqlc.FailTurnParams{ErrorText: "failed", ID: postTurn.ID},
	); err != nil {
		t.Fatalf("fail post turn: %v", err)
	}
	id = strconv.FormatInt(postTurn.ID, 10)
	if rec := postAdminAt(t, h.RetryTurn, "/admin/retry/"+id, id); rec.Code != http.StatusOK {
		t.Fatalf("post retry: status = %d", rec.Code)
	}
	used, _, err := h.RegistryForTest().UsageOn(ctx, "id-post", time.Now().UTC())
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if used <= 0 {
		t.Fatal("a successful post retry was not charged")
	}
	rows, err := usageRows(t, h, "id-post")
	if err != nil {
		t.Fatalf("usage rows: %v", err)
	}
	if len(rows) != 1 || rows[0].turnID == postTurn.ID {
		t.Errorf("usage rows = %+v, want one row for the new retry turn", rows)
	}
}

// A plain over-budget post gets 429 and its text back on an app-owned form; a
// Datastar post gets JSON with reason budget and no redirect.
func TestBudgetRefusalTransport(t *testing.T) {
	h, _ := setup(t)
	h.SetBudgetForTest(registry.Budget{Identity: 1, Global: 1})
	ctx := context.Background()
	if err := h.RegistryForTest().RecordUsage(ctx, "dave", h.WorldForTest().ID, 1, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/posts", strings.NewReader("body=keep+my+words"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/html")
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.CreatePost(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("plain status = %d, want 429", rec.Code)
	}
	page := rec.Body.String()
	if !strings.Contains(page, "keep my words") || !strings.Contains(page, "/worlds/test/posts") {
		t.Errorf("plain refusal lost the draft: %s", page)
	}

	datastar := datastarPost(t, h.CreatePost, "/posts", url.Values{"body": {"gone"}}, "dave")
	if datastar.Code != http.StatusTooManyRequests ||
		!strings.Contains(datastar.Body.String(), `"reason":"budget"`) {
		t.Errorf("datastar refusal = %d %s", datastar.Code, datastar.Body.String())
	}
}

func TestBudgetRefusesBeforeStoringAndAdminIsExempt(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 100, Global: 1000}})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	id, _, _ := in.redeem(t, code, "payer")
	if err := in.reg.RecordUsage(context.Background(), id.ID, in.heroesID, 100, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	b := in.newBrowser(t)
	b.login(in, "payer", "correct horse battery")
	worldURL, _ := b.play(in, "heroes")
	before := countWorldRows(t, in, in.heroesID, "turns")
	resp := b.postWorld(worldURL, url.Values{"body": {"this cannot run"}})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over budget: status = %d, want 429", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if after := countWorldRows(t, in, in.heroesID, "turns"); after != before {
		t.Errorf("refused post stored %d turns", after-before)
	}
	if used, _, err := in.reg.UsageOn(
		context.Background(),
		id.ID,
		time.Now().UTC(),
	); err != nil ||
		used != 100 {
		t.Errorf("usage = %d, err = %v, want unchanged 100", used, err)
	}

	adminIn := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 1, Global: 1}})
	admin := adminIn.newBrowser(t)
	admin.login(adminIn, "admin", acceptanceAdminPassword)
	adminWorld, _ := admin.play(adminIn, "heroes")
	resp = admin.postWorld(adminWorld, url.Values{"body": {"mockedit admin is exempt"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin post: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	waitFor(t, "the admin turn", func() bool {
		return countWorldRows(t, adminIn, adminIn.heroesID, "turns") > 0
	})
	used, _, err := adminIn.reg.UsageOn(context.Background(), adminIn.adminID, time.Now().UTC())
	if err != nil {
		t.Fatalf("admin usage: %v", err)
	}
	if used != 0 {
		t.Errorf("admin usage = %d, want 0", used)
	}
}

func TestBudgetStatusRouteAndGlobalLimit(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 1000, Global: 150}})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	first, _, _ := in.redeem(t, code, "first")
	_, code, _ = in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	second, _, _ := in.redeem(t, code, "second")
	if err := in.reg.RecordUsage(context.Background(), first.ID, in.heroesID, 100, 1); err != nil {
		t.Fatalf("usage first: %v", err)
	}
	if err := in.reg.RecordUsage(context.Background(), second.ID, in.atlasID, 50, 1); err != nil {
		t.Fatalf("usage second: %v", err)
	}

	one := in.newBrowser(t)
	one.login(in, "first", "correct horse battery")
	worldURL, _ := one.play(in, "heroes")
	resp := one.get(in.playURLFor("/worlds/heroes/budget"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("budget: status = %d", resp.StatusCode)
	}
	bodyText := body(t, resp)
	if !strings.Contains(bodyText, `"used":100`) || !strings.Contains(bodyText, `"limit":1000`) {
		t.Errorf("budget = %s, want this identity's numbers", bodyText)
	}

	// The global total is already at its limit, so a different identity with
	// room of its own is still refused.
	before := countWorldRows(t, in, in.heroesID, "turns")
	resp = one.postWorld(worldURL, url.Values{"body": {"global is full"}})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("global refusal: status = %d, want 429", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if after := countWorldRows(t, in, in.heroesID, "turns"); after != before {
		t.Error("a global refusal stored a turn")
	}

	anonymous := in.newBrowser(t)
	resp = anonymous.get(in.playURLFor("/worlds/heroes/budget"))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous budget: status = %d, want 401", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

// After lowering the global budget below used tokens a post is refused, and
// after clearing the row it is allowed again.
func TestDailyBudgetSettingAppliesAndClears(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 0, Global: 1_000_000}})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if err := in.reg.RecordUsage(ctx, member.ID, in.heroesID, 100, 1); err != nil {
		t.Fatal(err)
	}
	browser := in.newBrowser(t)
	browser.login(in, "member", "member-password")
	worldURL, _ := browser.play(in, "heroes")
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	if err := in.reg.SetDailyTokensGlobal(ctx, in.adminID, 50); err != nil {
		t.Fatal(err)
	}
	before := countWorldRows(t, in, in.heroesID, "turns")
	resp := browser.postWorld(worldURL, url.Values{"body": {"too poor already"}})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("post over the lowered budget status = %d, want 429", resp.StatusCode)
	}
	_ = body(t, resp)
	if after := countWorldRows(t, in, in.heroesID, "turns"); after != before {
		t.Fatal("a budget refusal stored a turn")
	}

	if err := in.reg.ClearDailyTokensGlobal(ctx, in.adminID); err != nil {
		t.Fatal(err)
	}
	resp = browser.postWorld(worldURL, url.Values{"body": {"rich again"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post after clearing the budget status = %d, want a redirect", resp.StatusCode)
	}
	_ = body(t, resp)
	waitFor(t, "the turn to finish", func() bool {
		return countWorldRows(t, in, in.heroesID, "changesets") > 0 &&
			countRunningTurns(t, in, in.heroesID) == 0
	})
}

// A stored 0 budget is unlimited and wins over a nonzero env value.
func TestStoredZeroBudgetBeatsTheEnvValue(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 10, Global: 10}})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if err := in.reg.RecordUsage(ctx, member.ID, in.heroesID, 100, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetDailyTokensGlobal(ctx, in.adminID, 0); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetDailyTokensIdentity(ctx, in.adminID, 0); err != nil {
		t.Fatal(err)
	}
	browser := in.newBrowser(t)
	browser.login(in, "member", "member-password")
	worldURL, _ := browser.play(in, "heroes")

	resp := browser.get(in.playURLFor("/worlds/heroes/budget"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("budget status = %d", resp.StatusCode)
	}
	text := body(t, resp)
	if !strings.Contains(text, `"limit":0`) {
		t.Fatalf("budget = %s, want the stored unlimited 0 over the env 10", text)
	}
	// And a post goes through despite usage past the env value.
	resp = browser.postWorld(worldURL, url.Values{"body": {"unlimited now"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf(
			"post under a stored unlimited budget status = %d, want a redirect",
			resp.StatusCode,
		)
	}
	_ = body(t, resp)
}
