package handlers

import (
	"context"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// VersionPlayForTest builds the play report of a version.
func (h *Handlers) VersionPlayForTest(
	ctx context.Context,
	version sqlc.SiteVersion,
) *webmaster.PlayReport {
	return h.versionPlay(ctx, version)
}
