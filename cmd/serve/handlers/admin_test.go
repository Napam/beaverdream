package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

func TestAdminPanelNeedsAnAdminPrincipal(t *testing.T) {
	h, _ := setup(t)

	anonymous := httptest.NewRecorder()
	h.Admin(anonymous, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if anonymous.Code != http.StatusNotFound {
		t.Fatalf("without principal: status = %d, want 404", anonymous.Code)
	}
	if strings.Contains(anonymous.Body.String(), "context budget") {
		t.Fatal("an anonymous request carries admin data")
	}

	member := httptest.NewRecorder()
	req := handlers.WithTestPrincipal(
		httptest.NewRequest(http.MethodGet, "/admin", nil), "m", "member", false, true)
	h.Admin(member, req)
	if member.Code != http.StatusNotFound {
		t.Fatalf("member: status = %d, want 404", member.Code)
	}

	admin := httptest.NewRecorder()
	req = withAdmin(httptest.NewRequest(http.MethodGet, "/admin", nil))
	h.Admin(admin, req)
	if admin.Code != http.StatusOK ||
		!strings.Contains(admin.Body.String(), "context budget") {
		t.Fatalf("admin: status = %d, want the panel", admin.Code)
	}
	if got := admin.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
	if got := admin.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
}

// The admin panel reads the same journal and shared state the page and the
// prompt do, so a stuck feed is visible without opening sqlite.
func TestAdminShowsTheJournalAndSharedState(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Css:           site.Css,
		Html:          site.Html,
		StateSchema:   `{"taps":{"op":"counter"}}`,
		JournalSchema: `{"moves":{"max":50,"rules":1}}`,
		Reason:        "test declares a feed",
	}); err != nil {
		t.Fatalf("create version: %v", err)
	}
	appendJournal(t, h.JournalAppend, "moves", `{"cell":4}`, 0, visitorA)
	if err := queries.UpsertSharedState(ctx, sqlc.UpsertSharedStateParams{
		Key:   "taps",
		Value: "7",
	}); err != nil {
		t.Fatalf("upsert state: %v", err)
	}

	site2 := getAdmin(t, h.AdminSite, "/admin/site")
	if site2.Code != http.StatusOK || !strings.Contains(site2.Body.String(), "journal schema") {
		t.Fatalf("site page = %d, want the journal schema", site2.Code)
	}
	if strings.Contains(site2.Body.String(), "taps = 7") {
		t.Error("the site page still shows shared state")
	}

	rec := getAdmin(t, h.AdminJournal, "/admin/journal")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"shared state",
		"taps = 7",
		"1 / 50 rows",
		publicID(visitorA),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("data page is missing %q", want)
		}
	}
}
