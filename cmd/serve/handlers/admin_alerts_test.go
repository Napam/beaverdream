package handlers_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// The overview groups the browser errors reported against the current page,
// busiest message first, each with a form that sends it to the model. An
// error from before this page version is not open against it.
func TestAdminOverviewGroupsAlertsAgainstTheCurrentPage(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	if body := getAdmin(
		t,
		h.Admin,
		"/admin",
	).Body.String(); strings.Contains(
		body,
		"browser alerts",
	) {
		t.Fatal("a world with no reports should show no alerts card")
	}

	report := func(message string) int64 {
		t.Helper()
		turn, err := queries.CreateTurn(ctx, sqlc.CreateTurnParams{
			Kind: webmaster.TurnAlert, Author: "browser", Body: message,
		})
		if err != nil {
			t.Fatalf("create alert turn: %v", err)
		}
		return turn.ID
	}
	report("Boom one")
	report("Boom one")
	report("Boom two")
	old := report("Boom old")
	if err := h.ExecForTest(
		ctx,
		"UPDATE turns SET created_at = '2001-01-01T00:00:00Z' WHERE id = "+strconv.FormatInt(
			old,
			10,
		),
	); err != nil {
		t.Fatalf("age the old report: %v", err)
	}

	body := getAdmin(t, h.Admin, "/admin").Body.String()
	for _, want := range []string{"Boom one", "Boom two", "2 reports", "1 report"} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview does not show %q", want)
		}
	}
	if strings.Contains(body, "Boom old") {
		t.Error("a report from before the current page shows as open against it")
	}
	if strings.Contains(body, "on v0,") {
		t.Error("the card names version 0 instead of the current page version")
	}
	if !strings.Contains(body, `/changeset"`) {
		t.Error("an alert group carries no fix form to the model")
	}
	if !strings.Contains(body, "Boom one") ||
		strings.Index(body, "Boom one") > strings.Index(body, "Boom two") {
		t.Error("the busier message does not come first")
	}
}
