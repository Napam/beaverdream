package handlers

import (
	"log/slog"
	"net/http"
	"net/url"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
)

// Lobby lists the ready worlds.
func (a *App) Lobby(w http.ResponseWriter, r *http.Request) {
	a.renderLobby(w, r, "")
}

func (a *App) renderLobby(w http.ResponseWriter, r *http.Request, message string) {
	p := principalFrom(r)
	worlds, err := a.reg.ListReadyWorlds(r.Context())
	if err != nil {
		a.logger.Error("Failed to list worlds", slog.Any("error", err))
		http.Error(w, "Could not load the worlds", http.StatusInternalServerError)
		return
	}
	view := pages.AppView{Name: p.DisplayName, Admin: p.Admin, CSRF: p.CSRFToken}
	view.Error = message
	view.NewWorldSlug = r.PostFormValue("slug")
	if message == "" {
		view.CreatedSlug = r.URL.Query().Get("created")
	}
	view.WorldCreationOpen, err = a.reg.WorldCreationOpen(r.Context())
	view.WorldCreationKnown = err == nil
	if err != nil {
		a.logger.Error("Failed to read world creation", slog.Any("error", err))
	}
	for _, world := range worlds {
		view.Worlds = append(view.Worlds, appWorld(world, r, a.cfg.Config))
	}
	view.Worlds = a.attachWorldHealth(r.Context(), view.Worlds)
	a.renderApp(w, r, pages.AppLobby(view))
}

func appWorld(world registry.World, r *http.Request, cfg Config) pages.AppWorld {
	return pages.AppWorld{
		ID:        world.ID,
		Slug:      world.Slug,
		Status:    world.Status,
		CreatedAt: world.CreatedAt,
		WorldURL:  playOrigin(r, cfg) + "/worlds/" + url.PathEscape(world.Slug) + "/",
	}
}
