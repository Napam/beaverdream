package handlers

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// lastChangeEntries is how many recent changes the section carries.
const lastChangeEntries = 3

// lastChangeRefusals is how many refused writes the section names.
const lastChangeRefusals = 5

// lastChangeForTurn builds the last change section for a turn. It reads
// nothing when the newest post does not answer a version a turn wrote in the
// window.
func (h *Handlers) lastChangeForTurn(
	ctx context.Context,
	current sqlc.SiteVersion,
	posts []sqlc.Post,
) []webmaster.LastChange {
	newest, ok := newestPostTime(posts)
	if !ok {
		return nil
	}
	rows, err := h.queries.ListLastChangeVersions(
		ctx,
		sqlc.ListLastChangeVersionsParams{
			BeforeID: current.ID,
			After:    newest.Add(-webmaster.LastChangeWindow).UTC().Format(sqliteTime),
			Until:    newest.UTC().Format(sqliteTime),
			Limit:    lastChangeEntries,
		},
	)
	if err != nil {
		return nil
	}
	changes := lastChangeSection(rows, posts)
	for i := range changes {
		if changes[i].Version == current.ID {
			changes[i].Refusals = h.versionRefusals(ctx, current.ID)
			return changes
		}
	}
	// The current page can be a heal, undo or restore, which is a
	// carry-forward and not a model change of its own. Its refused writes
	// still describe what visitors tried on the page the post answers, so the
	// section names that version before the older model changes.
	refusals := h.versionRefusals(ctx, current.ID)
	if len(refusals) == 0 {
		return changes
	}
	age, ok := changeAge(current.CreatedAt, newest)
	if !ok {
		return changes
	}
	return append([]webmaster.LastChange{{
		Version:  current.ID,
		Age:      age,
		Reason:   current.Reason,
		OldHTML:  current.Html,
		NewHTML:  current.Html,
		OldCSS:   current.Css,
		NewCSS:   current.Css,
		Refusals: refusals,
		Metadata: true,
	}}, changes...)
}

// lastChangeSection is the recent model changes among the given versions,
// newest first, each with the version before it. It is empty when no version
// landed in the window before the newest post. A version written by an admin
// carry-forward is not the model's attempt, so it is skipped.
func lastChangeSection(
	rows []sqlc.ListLastChangeVersionsRow,
	posts []sqlc.Post,
) []webmaster.LastChange {
	newest, ok := newestPostTime(posts)
	if !ok {
		return nil
	}
	changes := make([]webmaster.LastChange, 0, lastChangeEntries)
	for i, row := range rows {
		if len(changes) == lastChangeEntries || i+1 == len(rows) {
			break
		}
		if row.ID <= 1 || row.TurnKind != webmaster.TurnChangeset {
			continue
		}
		age, ok := changeAge(row.CreatedAt, newest)
		if !ok {
			continue
		}
		previous := rows[i+1]
		changes = append(changes, webmaster.LastChange{
			Version: row.ID,
			Age:     age,
			Reason:  row.Reason,
			OldHTML: previous.Html,
			NewHTML: row.Html,
			OldCSS:  previous.Css,
			NewCSS:  row.Css,
		})
	}
	return changes
}

// changeAge is how long before the newest post a version landed. A version
// outside the window reports false: the post is not answering it.
func changeAge(createdAt string, newest time.Time) (time.Duration, bool) {
	created, err := time.Parse(sqliteTime, createdAt)
	if err != nil {
		return 0, false
	}
	age := newest.Sub(created)
	if age < 0 || age > webmaster.LastChangeWindow {
		return 0, false
	}
	return age, true
}

// versionRefusals reads one version's refused journal and state writes, most
// frequent first. A version with no refusal reports nil.
func (h *Handlers) versionRefusals(ctx context.Context, versionID int64) []webmaster.Refusal {
	rows, err := h.queries.ListVersionStats(ctx, versionID)
	if err != nil {
		h.logger.Debug("Could not read a version's refusals",
			slog.Int64("version_id", versionID),
			slog.Any("error", err),
		)
		return nil
	}
	refusals := make([]webmaster.Refusal, 0, len(rows))
	for _, row := range rows {
		if row.Kind != statJournalRefused && row.Kind != statStateRefused {
			continue
		}
		refusals = append(refusals, webmaster.Refusal{Key: row.Key, N: row.N})
	}
	sort.SliceStable(refusals, func(i, j int) bool {
		return refusals[i].N > refusals[j].N
	})
	if len(refusals) > lastChangeRefusals {
		refusals = refusals[:lastChangeRefusals]
	}
	return refusals
}

// newestPostTime is when the last post of a batch was written. Admin turns
// have no posts.
func newestPostTime(posts []sqlc.Post) (time.Time, bool) {
	var newest time.Time
	for _, post := range posts {
		created, err := time.Parse(time.RFC3339Nano, post.CreatedAt)
		if err != nil {
			continue
		}
		if newest.IsZero() || created.After(newest) {
			newest = created
		}
	}
	return newest, !newest.IsZero()
}
