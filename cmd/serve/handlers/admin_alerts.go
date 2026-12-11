package handlers

import (
	"context"
	"log/slog"
	"sort"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/web/pages"
)

// alertReportCap bounds how many alert turns one overview load groups. The
// beacon already collapses bursts, so this only stops a broken page that
// finds a new message every stretch from filling the card.
const alertReportCap = 200

// adminAlerts groups the browser error reports against the current page:
// one group per message, busiest first. A failed read logs and shows no
// alerts, because the card must never stop the overview.
func (h *Handlers) adminAlerts(ctx context.Context, site sqlc.SiteVersion) []pages.AlertGroup {
	rows, err := h.queries.ListAlertsSince(ctx, sqlc.ListAlertsSinceParams{
		CreatedAt: site.CreatedAt,
		Limit:     alertReportCap,
	})
	if err != nil {
		h.logger.Error("Failed to list browser alerts", slog.Any("error", err))
		return nil
	}
	groups := make([]pages.AlertGroup, 0, len(rows))
	byMessage := make(map[string]int, len(rows))
	for _, row := range rows {
		if at, ok := byMessage[row.Body]; ok {
			groups[at].Count++
			groups[at].LastAt = row.CreatedAt
			continue
		}
		byMessage[row.Body] = len(groups)
		groups = append(groups, pages.AlertGroup{
			Message: row.Body,
			Count:   1,
			FirstAt: row.CreatedAt,
			LastAt:  row.CreatedAt,
		})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].Count > groups[j].Count
	})
	return groups
}
