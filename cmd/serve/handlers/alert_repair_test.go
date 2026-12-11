package handlers_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/web/pages"
)

// sendAlert writes one beacon report from a signed-in visitor. It returns the
// response so a test can drive it from a goroutine without using t.Fatal off
// the test goroutine.
func sendAlert(
	h *handlers.Handlers,
	identity, message string,
	version int64,
) *httptest.ResponseRecorder {
	body := `{"message":` + strconv.Quote(message) +
		`,"version":` + strconv.FormatInt(version, 10) + `}`
	req := httptest.NewRequest(http.MethodPost, "/errors", strings.NewReader(body))
	req = handlers.WithTestPrincipal(req, identity, identity, false, true)
	rec := httptest.NewRecorder()
	h.ClientError(rec, req)
	h.ForgetAlertForTest(message)
	return rec
}

// reportAlertAs sends one beacon report from a signed-in visitor and forgets
// the collapse window, so a test can repeat the same message.
func reportAlertAs(
	t *testing.T,
	h *handlers.Handlers,
	identity, message string,
	version int64,
) {
	t.Helper()
	if rec := sendAlert(h, identity, message, version); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}

func changeTurns(t *testing.T, queries *sqlc.Queries) []sqlc.ListChangesetsRow {
	t.Helper()
	turns, err := queries.ListChangesets(context.Background(), 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	return turns
}

// A page that throws the same error for two different visitors is not going to
// fix itself, so the second visitor starts one turn with the admin fix
// instruction.
func TestTwoVisitorsStartOneRepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)

	waitFor(t, "the alert repair", func() bool {
		turns := changeTurns(t, queries)
		return len(turns) == 1 && turns[0].Status != "running"
	})

	turns := changeTurns(t, queries)
	if len(turns) != 1 {
		t.Fatalf("turns = %d, want one repair", len(turns))
	}
	want := pages.AlertGroup{Message: message, Count: 2}.FixInstruction(current.ID)
	if turns[0].Body != want {
		t.Errorf("repair instruction = %q, want %q", turns[0].Body, want)
	}
	if turns[0].Author != "browser alert" {
		t.Errorf("repair author = %q, want browser alert", turns[0].Author)
	}
}

// One visitor repeating the same error is one source of evidence, however
// many reports they send. It never starts a repair on its own.
func TestOneVisitorCannotStartARepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	for range 3 {
		reportAlertAs(t, h, "dave", message, current.ID)
	}

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want none from one visitor", len(turns))
	}
}

// A version gets one repair. A third visitor after the repair starts nothing.
func TestThirdAlertStartsNoSecondRepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)

	waitFor(t, "the alert repair", func() bool {
		turns := changeTurns(t, queries)
		return len(turns) == 1 && turns[0].Status != "running"
	})
	reportAlertAs(t, h, "eve", message, current.ID)
	time.Sleep(200 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 1 {
		t.Fatalf("turns = %d, want one repair", len(turns))
	}
}

// A single report is normal noise and starts no turn.
func TestOneAlertStartsNoRepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	reportAlertAs(t, h, "dave", "reduce is not a function", current.ID)

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want none", len(turns))
	}
}

// Reports against a page that is no longer served never reach the room, so
// they cannot start a repair either.
func TestStaleAlertsStartNoRepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	old, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	declareJournal(t, queries, `{"moves":{"rules":1}}`)

	reportAlertAs(t, h, "dave", "reduce is not a function", old.ID)
	reportAlertAs(t, h, "kit", "reduce is not a function", old.ID)

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want none from a replaced page", len(turns))
	}
	if got := countAlerts(t, queries); got != 0 {
		t.Fatalf("alerts = %d, want none from a replaced page", got)
	}
}

// A beacon report without a version cannot be tied to the page that threw it,
// so it is diagnostic noise: recorded, and never corroboration.
func TestVersionlessAlertsStartNoRepair(t *testing.T) {
	h, queries := setup(t)

	const message = "reduce is not a function"
	reportAlertAs(t, h, "dave", message, 0)
	reportAlertAs(t, h, "kit", message, 0)

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want none from versionless reports", len(turns))
	}
	if got := countAlerts(t, queries); got != 2 {
		t.Fatalf("alerts = %d, want both reports kept", got)
	}
}

// A version a repair wrote does not start another repair: a broken fix goes to
// the admin card, not into another model turn.
func TestRepairVersionStartsNoFurtherRepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)

	var repaired sqlc.SiteVersion
	waitFor(t, "the first repair", func() bool {
		site, err := queries.CurrentSite(ctx)
		if err != nil || site.ID <= current.ID {
			return false
		}
		repaired = site
		return true
	})

	reportAlertAs(t, h, "dave", message, repaired.ID)
	reportAlertAs(t, h, "kit", message, repaired.ID)

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 1 {
		t.Fatalf("turns = %d, want the one repair that made the page", len(turns))
	}
}

// A reset deletes the repair history, and the next version reuses the id the
// repaired page had. The new page can earn its own repair.
func TestResetForgetsTheRepairClaim(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)
	var repaired sqlc.SiteVersion
	waitFor(t, "the first repair", func() bool {
		site, err := queries.CurrentSite(ctx)
		if err != nil || site.ID <= current.ID {
			return false
		}
		repaired = site
		return true
	})

	reset := postAdmin(t, h.ResetWorld, "/admin/reset", nil)
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status = %d", reset.Code)
	}
	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Html:   "<h1>after reset</h1>{{posts}}",
		Reason: "a new page",
	}); err != nil {
		t.Fatalf("create version: %v", err)
	}
	reused, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if reused.ID != repaired.ID {
		t.Fatalf("version id = %d, want the reused %d", reused.ID, repaired.ID)
	}

	reportAlertAs(t, h, "dave", message, reused.ID)
	reportAlertAs(t, h, "kit", message, reused.ID)

	waitFor(t, "the second repair", func() bool {
		site, err := queries.CurrentSite(ctx)
		return err == nil && site.ID > reused.ID
	})
}

// An unload forgets only memory. The database knows the page a repair wrote,
// so a reopened runtime does not repair it again.
func TestUnloadedRuntimeKeepsTheRepairGuard(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)
	var repaired sqlc.SiteVersion
	waitFor(t, "the first repair", func() bool {
		site, err := queries.CurrentSite(ctx)
		if err != nil || site.ID <= current.ID {
			return false
		}
		repaired = site
		return true
	})

	h.Close()
	reopened := h.ReopenForTest()
	t.Cleanup(reopened.Close)

	reportAlertAs(t, reopened, "dave", message, repaired.ID)
	reportAlertAs(t, reopened, "kit", message, repaired.ID)

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 1 {
		t.Fatalf("turns = %d, want the one repair before the unload", len(turns))
	}
}

// A repair queued against one version must not rewrite the page that replaced
// it while the worker waited for the changeset lock.
func TestRepairDoesNotRewriteAReplacedPage(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	release := h.LockChangesetsForTest()
	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)
	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Html:   "<h1>someone else wrote this</h1>{{posts}}",
		Reason: "a replacement",
	}); err != nil {
		t.Fatalf("create version: %v", err)
	}
	release()

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want no repair of the replaced page", len(turns))
	}
}

// Shutdown cancels a repair in flight and waits for its failure record before
// the world database closes. The repair never writes through a closed handle.
func TestCloseCancelsARepairAndWaits(t *testing.T) {
	var hold atomic.Bool
	hold.Store(true)
	inFlight := make(chan struct{})
	h, queries := setupWithModel(t, handlers.Config{},
		func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if !hold.Load() {
					next.ServeHTTP(w, r)
					return
				}
				select {
				case <-inFlight:
				default:
					close(inFlight)
				}
				<-r.Context().Done()
			})
		})
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)
	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("the repair model call never started")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Close()
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close waited for the model call instead of canceling it")
	}

	turns := changeTurns(t, queries)
	if len(turns) != 1 {
		t.Fatalf("turns = %d, want the canceled repair recorded", len(turns))
	}
	if turns[0].Status != "error" {
		t.Fatalf("repair status = %q, want the failure record before Close", turns[0].Status)
	}
}

// A world running a turn does not start a repair on top of it. The beacon
// queues the repair, and the worker runs it once the turn has released the
// changeset lock.
func TestBusyWorldWaitsBeforeRepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	h.BeginRunForTest("post", []string{"dave"})
	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want none while a turn runs", len(turns))
	}
	h.EndRunForTest()
	waitFor(t, "the queued repair", func() bool {
		turns := changeTurns(t, queries)
		return len(turns) == 1 && turns[0].Status != "running"
	})
}

// Admin work owns the changeset lock. A repair the beacon queued must not take
// the next turn while an instruction is already waiting.
func TestAdminWorkGoesBeforeARepair(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	h.HoldInstruction("make it pink", "admin")
	release := h.LockChangesetsForTest()
	reportAlertAs(t, h, "dave", message, current.ID)
	reportAlertAs(t, h, "kit", message, current.ID)
	release()

	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("turns = %d, want the repair to wait for admin work", len(turns))
	}
	h.RemoveInstructionForTest("make it pink", "admin")
}

// Automatic repairs are unmetered server work, so each world gets a small
// number per day. Two visitors cannot spend past it on a healthy page.
func TestRepairDailyCapStopsMoreRewrites(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	cap := handlers.DailyRepairCapForTest()
	const message = "reduce is not a function"
	for i := 0; i < cap; i++ {
		// Let the repaired page's timestamp fall behind the next page, so
		// only the daily cap is left to stop the next repair.
		time.Sleep(5 * time.Millisecond)
		page, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
			Html:   "<h1>page " + strconv.Itoa(i) + "</h1>{{posts}}",
			Reason: "a new page",
		})
		if err != nil {
			t.Fatalf("create page %d: %v", i, err)
		}
		reportAlertAs(t, h, "dave", message, page.ID)
		reportAlertAs(t, h, "kit", message, page.ID)
		waitFor(t, "the repair of page "+strconv.Itoa(i), func() bool {
			site, err := queries.CurrentSite(ctx)
			return err == nil && site.ID > page.ID
		})
	}

	time.Sleep(5 * time.Millisecond)
	spent, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Html:   "<h1>the last healthy page</h1>{{posts}}",
		Reason: "a new page",
	})
	if err != nil {
		t.Fatalf("create page: %v", err)
	}
	reportAlertAs(t, h, "dave", message, spent.ID)
	reportAlertAs(t, h, "kit", message, spent.ID)

	waitFor(t, "the worker to decline the repair", func() bool {
		return !h.HasWorkForTest()
	})
	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if site.ID != spent.ID {
		t.Fatalf("a repair ran past the daily cap: version %d -> %d", spent.ID, site.ID)
	}
}

// A person whose display name is "browser alert" writes a normal changeset.
// Their page is not a repair, so it can still earn one.
func TestDisplayNameDoesNotMarkARepairPage(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	identity, err := h.RegistryForTest().CreateIdentityWithPassword(
		ctx, "browser-alert", "correct horse battery", "browser alert",
	)
	if err != nil {
		t.Fatalf("create identity: %v", err)
	}
	rec := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"mocksay"},
	}, identity.ID)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("post status = %d", rec.Code)
	}

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	var page sqlc.SiteVersion
	waitFor(t, "the post's changeset", func() bool {
		site, err := queries.CurrentSite(ctx)
		if err != nil || site.ID <= seed.ID {
			return false
		}
		page = site
		return true
	})
	turns := changeTurns(t, queries)
	if len(turns) != 1 || turns[0].Author != "browser alert" {
		t.Fatalf("turns = %+v, want one authored by the display name", turns)
	}

	const message = "reduce is not a function"
	reportAlertAs(t, h, "dave", message, page.ID)
	reportAlertAs(t, h, "kit", message, page.ID)

	waitFor(t, "the repair of a normal page", func() bool {
		return len(changeTurns(t, queries)) == 2
	})
}

// A report stores the page stamp it read, not just the id, so the count can
// tell one page from a later page that reused its id.
func TestAlertKeepsThePageStamp(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	reportAlertAs(t, h, "dave", "reduce is not a function", current.ID)

	turn, err := queries.LatestAlert(ctx)
	if err != nil {
		t.Fatalf("latest alert: %v", err)
	}
	if turn.ReportedVersionAt != current.CreatedAt {
		t.Errorf("alert stamp = %q, want the page's %q", turn.ReportedVersionAt, current.CreatedAt)
	}
}

// A beacon that reached the server before a reset must not store a bound
// report after it. The seed keeps its id and stamp, so such a report would
// count with a later one and start a repair of the page that was never reset.
func TestSeedBeaconCannotStraddleAReset(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	const message = "reduce is not a function"

	paused := make(chan struct{})
	resume := make(chan struct{})
	var pausedOnce atomic.Bool
	handlers.SetAlertBeforeInsertHookForTest(func() {
		if pausedOnce.CompareAndSwap(false, true) {
			close(paused)
			<-resume
		}
	})
	t.Cleanup(func() { handlers.SetAlertBeforeInsertHookForTest(nil) })

	code := make(chan int, 1)
	go func() {
		code <- sendAlert(h, "dave", message, seed.ID).Code
	}()
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("the beacon never reached the insert")
	}

	resetCode := make(chan int, 1)
	go func() {
		resetCode <- postAdmin(t, h.ResetWorld, "/admin/reset", nil).Code
	}()
	// While the beacon holds the reset boundary open, the reset cannot land.
	// A reset that completes here means the report can be stored after it.
	early := false
	select {
	case got := <-resetCode:
		early = true
		if got != http.StatusOK {
			t.Fatalf("reset status = %d", got)
		}
	case <-time.After(200 * time.Millisecond):
	}
	if early {
		t.Fatal("the reset completed while the beacon held the reset boundary")
	}

	close(resume)
	select {
	case got := <-code:
		if got != http.StatusNoContent {
			t.Fatalf("beacon status = %d", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the beacon never returned")
	}
	select {
	case got := <-resetCode:
		if got != http.StatusOK {
			t.Fatalf("reset status = %d", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reset never returned")
	}

	// The same visitor and message after the reset must be the only report.
	reportAlertAs(t, h, "kit", message, seed.ID)
	time.Sleep(300 * time.Millisecond)
	if turns := changeTurns(t, queries); len(turns) != 0 {
		t.Fatalf("a report stored across the reset started a repair: %+v", turns)
	}
}

// A beacon waiting on the registry's lobby counter must not hold up a reset:
// the report is already stored, and the counter is only a cache.
func TestBeaconRegistryWaitDoesNotStallReset(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	// An immediate transaction holds the registry's write lock, so the
	// counter write blocks until it is released.
	tx, err := h.RegistryForTest().DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("lock the registry: %v", err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = tx.Rollback()
		}
	}
	t.Cleanup(release)

	code := make(chan int, 1)
	go func() {
		code <- sendAlert(h, "dave", "reduce is not a function", seed.ID).Code
	}()
	stored := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if _, err := queries.LatestAlert(ctx); err == nil {
			stored = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !stored {
		t.Fatal("the report was never stored")
	}

	resetCode := make(chan int, 1)
	go func() {
		resetCode <- postAdmin(t, h.ResetWorld, "/admin/reset", nil).Code
	}()
	select {
	case got := <-resetCode:
		if got != http.StatusOK {
			t.Fatalf("reset status = %d", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the reset waited on a beacon's registry write")
	}
	release()
	select {
	case <-code:
	case <-time.After(6 * time.Second):
		t.Fatal("the beacon never returned")
	}
}
