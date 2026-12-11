package handlers

import (
	"context"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// lastChangeForTurn loads the version before the current one and builds the
// last change section for a turn. It reads nothing when the newest post does
// not answer a version a turn wrote in the window.
func (h *Handlers) lastChangeForTurn(
	ctx context.Context,
	current sqlc.SiteVersion,
	posts []sqlc.Post,
) *webmaster.LastChange {
	if _, ok := lastChangeAge(current, posts); !ok {
		return nil
	}
	previous, err := h.queries.GetSiteVersion(ctx, current.ID-1)
	if err != nil {
		return nil
	}
	return lastChangeSection(current, previous, posts)
}

// lastChangeSection is the last change data for a turn answering the given
// posts. It is nil when no post triggered the turn, or when the current
// version is older than webmaster.LastChangeWindow before the newest post:
// then the post is not answering that change.
func lastChangeSection(
	current, previous sqlc.SiteVersion,
	posts []sqlc.Post,
) *webmaster.LastChange {
	age, ok := lastChangeAge(current, posts)
	if !ok {
		return nil
	}
	return &webmaster.LastChange{
		Version: current.ID,
		Age:     age,
		Reason:  current.Reason,
		OldHTML: previous.Html,
		NewHTML: current.Html,
		OldCSS:  previous.Css,
		NewCSS:  current.Css,
	}
}

// lastChangeAge is how long before the newest post the current version landed.
// A seed, a version no turn wrote, a turn with no post, and a version outside
// the window report false: the section has nothing to answer.
func lastChangeAge(
	current sqlc.SiteVersion,
	posts []sqlc.Post,
) (time.Duration, bool) {
	if current.ID <= 1 || !current.TurnID.Valid {
		return 0, false
	}
	created, err := time.Parse(sqliteTime, current.CreatedAt)
	if err != nil {
		return 0, false
	}
	newest, ok := newestPostTime(posts)
	if !ok {
		return 0, false
	}
	age := newest.Sub(created)
	if age < 0 || age > webmaster.LastChangeWindow {
		return 0, false
	}
	return age, true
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
