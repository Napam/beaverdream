package handlers

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

func changeVersion(id int64, createdAt string, turnID int64) sqlc.SiteVersion {
	return sqlc.SiteVersion{
		ID:        id,
		Css:       "h1{color:red}",
		Html:      "<h1>old</h1>",
		Reason:    "made the sun yellow",
		CreatedAt: createdAt,
		TurnID:    sql.NullInt64{Int64: turnID, Valid: turnID > 0},
	}
}

func changePost(createdAt string) sqlc.Post {
	return sqlc.Post{ID: 7, Author: "dave", Body: "it is still red", CreatedAt: createdAt}
}

// The section belongs to a post that answers a version a turn just wrote.
func TestLastChangeSectionCoversARecentTurnVersion(t *testing.T) {
	current := changeVersion(12, "2026-12-11T10:00:00.000Z", 5)
	current.Html = "<h1>yellow</h1>"
	current.Css = "h1{color:gold}"
	previous := changeVersion(11, "2026-12-11T09:00:00.000Z", 4)

	change := lastChangeSection(current, previous, []sqlc.Post{
		changePost("2026-12-11T10:05:00.000Z"),
	})
	if change == nil {
		t.Fatal("a recent turn version got no last change section")
	}
	if change.Version != 12 || change.Reason != "made the sun yellow" {
		t.Errorf("change = %+v", change)
	}
	if change.Age != 5*time.Minute {
		t.Errorf("age = %v, want 5m", change.Age)
	}
	if change.OldHTML != "<h1>old</h1>" || change.NewHTML != "<h1>yellow</h1>" {
		t.Errorf("html = %q -> %q", change.OldHTML, change.NewHTML)
	}
	if change.OldCSS != "h1{color:red}" || change.NewCSS != "h1{color:gold}" {
		t.Errorf("css = %q -> %q", change.OldCSS, change.NewCSS)
	}
}

func TestLastChangeSectionSkipsWhatItCannotAnswer(t *testing.T) {
	recent := "2026-12-11T10:00:00.000Z"
	seed := changeVersion(1, recent, 0)
	seedOnly := sqlc.SiteVersion{ID: 1, CreatedAt: recent}
	noTurn := changeVersion(12, recent, 0)
	turned := changeVersion(12, recent, 5)
	previous := changeVersion(11, "2026-12-11T09:00:00.000Z", 4)

	cases := []struct {
		name     string
		current  sqlc.SiteVersion
		previous sqlc.SiteVersion
		posts    []sqlc.Post
	}{
		{"seed", seed, sqlc.SiteVersion{}, []sqlc.Post{changePost("2026-12-11T10:05:00.000Z")}},
		{
			"seed without a turn",
			seedOnly,
			sqlc.SiteVersion{},
			[]sqlc.Post{changePost("2026-12-11T10:05:00.000Z")},
		},
		{"no turn", noTurn, previous, []sqlc.Post{changePost("2026-12-11T10:05:00.000Z")}},
		{"old", turned, previous, []sqlc.Post{changePost("2026-12-11T10:31:00.000Z")}},
		{
			"post before the version",
			turned,
			previous,
			[]sqlc.Post{changePost("2026-12-11T09:55:00.000Z")},
		},
		{"no trigger post", turned, previous, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if change := lastChangeSection(c.current, c.previous, c.posts); change != nil {
				t.Errorf("got a last change section: %+v", change)
			}
		})
	}
}
