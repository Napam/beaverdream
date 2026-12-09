package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

func TestStateReadsAndWritesDeclaredKeys(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Css:         seed.Css,
		Html:        seed.Html,
		StateSchema: `{"votes":{"op":"counter"},"vibes":{"op":"list","max":2},"weather":{"op":"choice","options":["rain","sun"]}}`,
		Reason:      "state test",
	}); err != nil {
		t.Fatalf("create version: %v", err)
	}

	page := httptest.NewRecorder()
	pageReq := httptest.NewRequest(http.MethodGet, "/", nil)
	pageReq = withIdentity(pageReq, "dave")
	h.Index(page, pageReq)
	if !strings.Contains(page.Body.String(), `id="bd-state"`) {
		t.Error("page does not carry the shared-state tag")
	}

	read := httptest.NewRecorder()
	h.State(read, httptest.NewRequest(http.MethodGet, "/state", nil))
	if read.Code != http.StatusOK {
		t.Fatalf("state status = %d", read.Code)
	}
	for _, want := range []string{`"votes":{"op":"counter"}`, `"votes":0`, `"vibes":[]`, `"weather":{}`} {
		if !strings.Contains(read.Body.String(), want) {
			t.Errorf("state response is missing %q: %s", want, read.Body.String())
		}
	}

	for i, name := range []string{"dave", "kit"} {
		want := i + 1
		rec := stateForm(t, h.SetState, "votes", url.Values{}, name)
		if rec.Code != http.StatusOK {
			t.Fatalf("vote status = %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"value":`+strconv.Itoa(want)) {
			t.Errorf("vote response = %s", rec.Body.String())
		}
	}

	vibe := stateForm(t, h.SetState, "vibes", url.Values{"value": {"quiet"}}, "kit")
	if vibe.Code != http.StatusOK {
		t.Fatalf("list status = %d", vibe.Code)
	}
	if !strings.Contains(vibe.Body.String(), `"author":"kit"`) {
		t.Errorf("list response = %s", vibe.Body.String())
	}

	choice := stateForm(t, h.SetState, "weather", url.Values{"value": {"rain"}}, "dave")
	if choice.Code != http.StatusOK {
		t.Fatalf("choice status = %d", choice.Code)
	}
	if !strings.Contains(choice.Body.String(), `"rain":1`) {
		t.Errorf("choice response = %s", choice.Body.String())
	}

	bad := stateForm(t, h.SetState, "nope", url.Values{}, "dave")
	if bad.Code != http.StatusNotFound {
		t.Errorf("unknown key status = %d, want 404", bad.Code)
	}

	anonymous := stateForm(t, h.SetState, "votes", url.Values{}, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d, want 401", anonymous.Code)
	}
}
