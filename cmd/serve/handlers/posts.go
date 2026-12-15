package handlers

import (
	"context"
	"fmt"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

const (
	// personaName is the webmaster's name on the page. Reply rows stored
	// before the rename carry the role word "webmaster"; the kind tells them
	// apart, so they show the current name without a data migration.
	personaName = "Naps"
)

// authorName resolves a stored identity id to the display name the world and
// the model read. A missing or disabled identity keeps the id, so a world
// restored without its registry still shows something.
func (h *Handlers) authorName(ctx context.Context, id string) string {
	if id == "" || h.reg == nil {
		return id
	}
	switch id {
	case "admin", "browser", "server", "webmaster":
		return id
	}
	identity, err := h.reg.GetIdentity(ctx, id)
	if err != nil || identity.Disabled() || identity.DisplayName == "" {
		return id
	}
	return identity.DisplayName
}

// authorResolver caches display-name lookups for one room build. It skips
// replies, whose author the room renderer never reads.
type authorResolver struct {
	names  map[string]string
	lookup func(context.Context, string) string
}

func (h *Handlers) newAuthorResolver() *authorResolver {
	return &authorResolver{
		names:  make(map[string]string),
		lookup: h.authorName,
	}
}

func (r *authorResolver) author(ctx context.Context, id string) string {
	if name, ok := r.names[id]; ok {
		return name
	}
	name := r.lookup(ctx, id)
	r.names[id] = name
	return name
}

func (r *authorResolver) turnAuthor(ctx context.Context, kind, author string) string {
	if kind == webmaster.TurnPost {
		return r.author(ctx, author)
	}
	return author
}

// replyAuthor names the webmaster on the page. A legacy reply row stores the
// role word, so it reads as the current name.
func (h *Handlers) replyAuthor(ctx context.Context, author string) string {
	if author == "webmaster" || author == personaName {
		return personaName
	}
	return h.authorName(ctx, author)
}

func (h *Handlers) postFromRow(ctx context.Context, row sqlc.Post) webmaster.Post {
	var author string
	if row.Kind == webmaster.TurnReply {
		author = h.replyAuthor(ctx, row.Author)
	} else {
		author = h.authorName(ctx, row.Author)
	}
	return webmaster.Post{
		ID:       row.ID,
		Author:   author,
		AuthorID: row.Author,
		Body:     row.Body,
		When:     webmaster.FormatWhen(row.CreatedAt),
		At:       row.CreatedAt,
		Kind:     row.Kind,
	}
}

// createdPost adapts the insert row to the view model the rest of the handler
// already speaks.
func createdPost(row sqlc.CreatePostRow) sqlc.Post {
	return sqlc.Post(row)
}

// recentPosts returns the newest limit posts, oldest first, which is the order
// both the page and the prompt want.
func (h *Handlers) recentPosts(ctx context.Context, limit int64) ([]sqlc.Post, error) {
	rows, err := h.queries.ListRecentPosts(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent posts: %w", err)
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

// adminAuthor is how the panel names an admin instruction's sender: the role
// word and the signed-in display name. The model prompt and the room log keep
// the bare role, which no visitor can claim.
func adminAuthor(ctx context.Context) string {
	p, _ := ctx.Value(principalKey{}).(*principal)
	if p == nil || p.DisplayName == "" {
		return "admin"
	}
	return "admin (" + p.DisplayName + ")"
}

func postAuthors(posts []sqlc.Post) []string {
	seen := make(map[string]bool, len(posts))
	authors := make([]string, 0, len(posts))
	for _, post := range posts {
		author := post.Author
		if author == "" {
			author = "anon"
		}
		if seen[author] {
			continue
		}
		seen[author] = true
		authors = append(authors, author)
	}
	return authors
}

// postAuthorNames is postAuthors with identity ids resolved for the admin
// panel and the turn row. The room log reads names, never raw ids.
func (h *Handlers) postAuthorNames(ctx context.Context, posts []sqlc.Post) []string {
	ids := postAuthors(posts)
	for i, id := range ids {
		ids[i] = h.authorName(ctx, id)
	}
	return ids
}

// postAuthorIDs is the distinct stored identity ids of a batch, which budget
// usage charges. The empty author is nobody.
func postAuthorIDs(posts []sqlc.Post) []string {
	seen := make(map[string]bool, len(posts))
	ids := make([]string, 0, len(posts))
	for _, post := range posts {
		if post.Author == "" || seen[post.Author] {
			continue
		}
		seen[post.Author] = true
		ids = append(ids, post.Author)
	}
	return ids
}
