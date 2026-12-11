package handlers

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/db"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	_ "modernc.org/sqlite"
)

// changeRow is one version as the section query returns it, newest first.
func changeRow(id int64, createdAt, kind, html string) sqlc.ListLastChangeVersionsRow {
	return sqlc.ListLastChangeVersionsRow{
		ID:        id,
		Css:       "h1{color:red}",
		Html:      html,
		Reason:    "made the sun yellow",
		CreatedAt: createdAt,
		TurnID:    sql.NullInt64{Int64: id, Valid: id > 1},
		TurnKind:  kind,
	}
}

func changePost(createdAt string) sqlc.Post {
	return sqlc.Post{ID: 7, Author: "dave", Body: "it is still red", CreatedAt: createdAt}
}

// Three model changes in the window come back newest first, each diffed
// against the version that came before it, not against the current id minus
// one.
func TestLastChangeSectionListsRecentChangesNewestFirst(t *testing.T) {
	rows := []sqlc.ListLastChangeVersionsRow{
		changeRow(12, "2026-12-11T10:00:00.000Z", "changeset", "<h1>four</h1>"),
		changeRow(11, "2026-12-11T09:58:00.000Z", "changeset", "<h1>three</h1>"),
		changeRow(10, "2026-12-11T09:56:00.000Z", "changeset", "<h1>two</h1>"),
		changeRow(9, "2026-12-11T09:54:00.000Z", "changeset", "<h1>one</h1>"),
	}
	changes := lastChangeSection(rows, []sqlc.Post{
		changePost("2026-12-11T10:05:00.000Z"),
	})
	if len(changes) != 3 {
		t.Fatalf("changes = %d, want 3: %+v", len(changes), changes)
	}
	wantVersions := []int64{12, 11, 10}
	wantAges := []time.Duration{5 * time.Minute, 7 * time.Minute, 9 * time.Minute}
	for i, change := range changes {
		if change.Version != wantVersions[i] {
			t.Errorf("change %d version = %d, want %d", i, change.Version, wantVersions[i])
		}
		if change.Age != wantAges[i] {
			t.Errorf("change %d age = %v, want %v", i, change.Age, wantAges[i])
		}
	}
	if changes[0].OldHTML != "<h1>three</h1>" || changes[0].NewHTML != "<h1>four</h1>" {
		t.Errorf("newest html = %q -> %q", changes[0].OldHTML, changes[0].NewHTML)
	}
	if changes[2].OldHTML != "<h1>one</h1>" || changes[2].NewHTML != "<h1>two</h1>" {
		t.Errorf("oldest html = %q -> %q", changes[2].OldHTML, changes[2].NewHTML)
	}
}

// A seed, a version no changeset wrote, a post before the version and a turn
// with no post leave the section out.
func TestLastChangeSectionSkipsWhatItCannotAnswer(t *testing.T) {
	recent := "2026-12-11T10:00:00.000Z"
	posts := []sqlc.Post{changePost("2026-12-11T10:05:00.000Z")}

	cases := []struct {
		name string
		rows []sqlc.ListLastChangeVersionsRow
		post []sqlc.Post
	}{
		{
			name: "seed",
			rows: []sqlc.ListLastChangeVersionsRow{
				changeRow(1, recent, "changeset", "<h1>seed</h1>"),
			},
			post: posts,
		},
		{
			name: "no turn",
			rows: []sqlc.ListLastChangeVersionsRow{
				changeRow(12, recent, "", "<h1>new</h1>"),
				changeRow(11, recent, "changeset", "<h1>old</h1>"),
			},
			post: posts,
		},
		{
			name: "post before the version",
			rows: []sqlc.ListLastChangeVersionsRow{
				changeRow(12, recent, "changeset", "<h1>new</h1>"),
				changeRow(11, recent, "changeset", "<h1>old</h1>"),
			},
			post: []sqlc.Post{changePost("2026-12-11T09:55:00.000Z")},
		},
		{
			name: "no trigger post",
			rows: []sqlc.ListLastChangeVersionsRow{
				changeRow(12, recent, "changeset", "<h1>new</h1>"),
				changeRow(11, recent, "changeset", "<h1>old</h1>"),
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if changes := lastChangeSection(c.rows, c.post); len(changes) != 0 {
				t.Errorf("got a last change section: %+v", changes)
			}
		})
	}
}

// A change older than the window is not what the newest post answers, even
// when a newer change is.
func TestLastChangeSectionDropsAChangeOutsideTheWindow(t *testing.T) {
	rows := []sqlc.ListLastChangeVersionsRow{
		changeRow(13, "2026-12-11T10:00:00.000Z", "changeset", "<h1>new</h1>"),
		changeRow(12, "2026-12-11T09:34:00.000Z", "changeset", "<h1>old</h1>"),
		changeRow(11, "2026-12-11T09:30:00.000Z", "changeset", "<h1>older</h1>"),
	}
	changes := lastChangeSection(rows, []sqlc.Post{
		changePost("2026-12-11T10:05:00.000Z"),
	})
	if len(changes) != 1 || changes[0].Version != 13 {
		t.Fatalf("changes = %+v, want only version 13", changes)
	}
	if changes[0].OldHTML != "<h1>old</h1>" {
		t.Errorf("version 13 diffed against %q, want its own predecessor", changes[0].OldHTML)
	}
}

// An undo, restore or heal version is a carry-forward, not the model's
// attempt, so it is skipped and the next older version supplies the diff.
func TestLastChangeSectionSkipsAdminCarryVersions(t *testing.T) {
	rows := []sqlc.ListLastChangeVersionsRow{
		changeRow(13, "2026-12-11T10:00:00.000Z", "changeset", "<h1>model</h1>"),
		changeRow(12, "2026-12-11T09:59:00.000Z", "undo", "<h1>carried</h1>"),
		changeRow(11, "2026-12-11T09:58:00.000Z", "changeset", "<h1>before undo</h1>"),
		changeRow(10, "2026-12-11T09:57:00.000Z", "heal", "<h1>healed</h1>"),
	}
	changes := lastChangeSection(rows, []sqlc.Post{
		changePost("2026-12-11T10:05:00.000Z"),
	})
	if len(changes) != 2 {
		t.Fatalf("changes = %d, want the two model changes: %+v", len(changes), changes)
	}
	if changes[0].Version != 13 || changes[1].Version != 11 {
		t.Fatalf("versions = %d, %d, want 13, 11", changes[0].Version, changes[1].Version)
	}
	if changes[0].OldHTML != "<h1>carried</h1>" || changes[0].NewHTML != "<h1>model</h1>" {
		t.Errorf("newest html = %q -> %q", changes[0].OldHTML, changes[0].NewHTML)
	}
	if changes[1].OldHTML != "<h1>healed</h1>" || changes[1].NewHTML != "<h1>before undo</h1>" {
		t.Errorf("older html = %q -> %q", changes[1].OldHTML, changes[1].NewHTML)
	}
}

// lastChangeDB opens a migrated world so a test can exercise the section query
// against real rows.
func lastChangeDB(t *testing.T) (*sql.DB, *sqlc.Queries) {
	t.Helper()
	conn, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "world.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := db.RunMigrations(
		context.Background(),
		beaverdream.WorldMigrationsFS,
		conn,
		logger,
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return conn, sqlc.New(conn)
}

// insertTurnVersion writes one turn and the version it made at a fixed time.
func insertTurnVersion(
	t *testing.T,
	conn *sql.DB,
	kind, reason, html, createdAt string,
) int64 {
	t.Helper()
	ctx := context.Background()
	var turnID int64
	if err := conn.QueryRowContext(ctx,
		`INSERT INTO turns (kind, author, body, created_at) VALUES (?, '', '', ?)
		 RETURNING id`, kind, createdAt,
	).Scan(&turnID); err != nil {
		t.Fatalf("insert %s turn: %v", kind, err)
	}
	var versionID int64
	if err := conn.QueryRowContext(ctx,
		`INSERT INTO site_versions (html, reason, turn_id, created_at)
		 VALUES (?, ?, ?, ?) RETURNING id`,
		html, reason, turnID, createdAt,
	).Scan(&versionID); err != nil {
		t.Fatalf("insert version: %v", err)
	}
	return versionID
}

// A run of carry-forward versions between the model changes and the newest
// post must not push those changes out of the section.
func TestLastChangeFindsChangesBehindCarryForwards(t *testing.T) {
	conn, queries := lastChangeDB(t)
	ctx := context.Background()

	first := insertTurnVersion(
		t,
		conn,
		"changeset",
		"one",
		"<h1>one</h1>",
		"2026-12-11T10:00:00.000Z",
	)
	second := insertTurnVersion(
		t,
		conn,
		"changeset",
		"two",
		"<h1>two</h1>",
		"2026-12-11T10:01:00.000Z",
	)
	third := insertTurnVersion(
		t,
		conn,
		"changeset",
		"three",
		"<h1>three</h1>",
		"2026-12-11T10:02:00.000Z",
	)
	currentID := third
	for i := 0; i < 12; i++ {
		at := time.Date(2026, 12, 11, 10, 3+i, 0, 0, time.UTC).Format(sqliteTime)
		currentID = insertTurnVersion(t, conn, "undo", "carried", "<h1>carried</h1>", at)
	}
	current, err := queries.GetSiteVersion(ctx, currentID)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	h := &Handlers{queries: queries}
	changes := h.lastChangeForTurn(ctx, current, []sqlc.Post{
		changePost("2026-12-11T10:15:00.000Z"),
	})
	if len(changes) != 3 {
		t.Fatalf("changes = %d, want the three model changes: %+v", len(changes), changes)
	}
	want := []int64{third, second, first}
	for i, change := range changes {
		if change.Version != want[i] {
			t.Errorf("change %d version = %d, want %d", i, change.Version, want[i])
		}
	}
	if changes[0].OldHTML != "<h1>two</h1>" || changes[0].NewHTML != "<h1>three</h1>" {
		t.Errorf("newest diff = %q -> %q", changes[0].OldHTML, changes[0].NewHTML)
	}
}

// Versions written after the post that triggered the turn are not answering
// it, so they must not hide changes that are.
func TestLastChangeSkipsVersionsAfterTheTriggerPost(t *testing.T) {
	conn, queries := lastChangeDB(t)
	ctx := context.Background()

	first := insertTurnVersion(
		t,
		conn,
		"changeset",
		"one",
		"<h1>one</h1>",
		"2026-12-11T10:00:00.000Z",
	)
	second := insertTurnVersion(
		t,
		conn,
		"changeset",
		"two",
		"<h1>two</h1>",
		"2026-12-11T10:01:00.000Z",
	)
	third := insertTurnVersion(
		t,
		conn,
		"changeset",
		"three",
		"<h1>three</h1>",
		"2026-12-11T10:02:00.000Z",
	)
	currentID := third
	for i := 0; i < 12; i++ {
		at := time.Date(2026, 12, 11, 10, 6+i, 0, 0, time.UTC).Format(sqliteTime)
		currentID = insertTurnVersion(t, conn, "undo", "later", "<h1>later</h1>", at)
	}
	current, err := queries.GetSiteVersion(ctx, currentID)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	h := &Handlers{queries: queries}
	changes := h.lastChangeForTurn(ctx, current, []sqlc.Post{
		changePost("2026-12-11T10:05:00.000Z"),
	})
	if len(changes) != 3 {
		t.Fatalf("changes = %d, want the three changes before the post: %+v", len(changes), changes)
	}
	want := []int64{third, second, first}
	for i, change := range changes {
		if change.Version != want[i] {
			t.Errorf("change %d version = %d, want %d", i, change.Version, want[i])
		}
	}
}

// A heal, undo or restore as the current page is shown with its own version
// label so its refusals keep their diagnostic context.
func TestLastChangeLabelsCurrentCarryRefusals(t *testing.T) {
	conn, queries := lastChangeDB(t)
	ctx := context.Background()

	insertTurnVersion(
		t, conn, "changeset", "the model's page",
		"<h1>model</h1>{{posts}}", "2026-12-11T10:00:00.000Z",
	)
	carried := insertTurnVersion(
		t, conn, "undo", "carried the last page",
		"<h1>model</h1>{{posts}}", "2026-12-11T10:04:00.000Z",
	)
	if err := queries.BumpVersionStat(ctx, sqlc.BumpVersionStatParams{
		VersionID: carried,
		Kind:      statJournalRefused,
		Key:       "moves:rules",
	}); err != nil {
		t.Fatalf("bump stat: %v", err)
	}
	current, err := queries.GetSiteVersion(ctx, carried)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	h := &Handlers{queries: queries}
	changes := h.lastChangeForTurn(ctx, current, []sqlc.Post{
		changePost("2026-12-11T10:05:00.000Z"),
	})
	if len(changes) == 0 {
		t.Fatal("the section is empty")
	}
	if changes[0].Version != carried {
		t.Fatalf("first version = %d, want the current page %d", changes[0].Version, carried)
	}
	if len(changes[0].Refusals) != 1 || changes[0].Refusals[0].Key != "moves:rules" {
		t.Fatalf("refusals = %+v, want the current page's refused write", changes[0].Refusals)
	}
	if len(changes) < 2 || changes[1].Version == carried {
		t.Fatalf("changes = %+v, want the older model change too", changes)
	}
}

// A turn with no posts has nothing to answer, so there is no last change.
func TestLastChangeWithoutPostsHasNothing(t *testing.T) {
	conn, queries := lastChangeDB(t)
	ctx := context.Background()

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	_ = conn
	h := &Handlers{queries: queries}
	if changes := h.lastChangeForTurn(ctx, current, nil); len(changes) != 0 {
		t.Fatalf("changes = %+v, want none without a post", changes)
	}
}
