package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/worlds"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
)

// CreateWorld makes a world file and its registry row.
func (a *App) CreateWorld(w http.ResponseWriter, r *http.Request) {
	_, message, wrote := a.createWorld(w, r)
	if wrote {
		return
	}
	if message != "" {
		a.renderAdmin(w, r, pages.AdminWorlds, message, "")
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// CreateLobbyWorld creates a shared world and returns to its lobby card.
func (a *App) CreateLobbyWorld(w http.ResponseWriter, r *http.Request) {
	world, message, wrote := a.createWorld(w, r)
	if wrote {
		return
	}
	if message != "" {
		a.renderLobby(w, r, message)
		return
	}
	http.Redirect(
		w,
		r,
		"/?created="+url.QueryEscape(world.Slug)+"#world-"+url.PathEscape(world.Slug),
		http.StatusSeeOther,
	)
}

func (a *App) createWorld(w http.ResponseWriter, r *http.Request) (*registry.World, string, bool) {
	if !a.requireCSRF(w, r) {
		return nil, "", true
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return nil, "", true
	}
	p := principalFrom(r)
	if p == nil {
		http.Error(w, "Sign in first", http.StatusForbidden)
		return nil, "", true
	}
	slug := strings.TrimSpace(r.FormValue("slug"))
	world, err := a.worlds.Create(r.Context(), p.IdentityID, slug)
	switch {
	case errors.Is(err, registry.ErrWorldExists):
		return nil, "that name is taken.", false
	case errors.Is(err, worlds.ErrInvalidSlug):
		return nil, "use lowercase letters, digits and dashes.", false
	case errors.Is(err, registry.ErrWorldCreationClosed):
		return nil, "making worlds is closed right now. an admin can open it.", false
	case errors.Is(err, registry.ErrForbidden):
		return nil, "could not create the world", false
	case err != nil:
		a.logger.Error("Failed to create a world", slog.Any("error", err))
		return nil, "could not create the world", false
	}
	a.logger.Info(
		"World created",
		slog.String(
			"world_id",
			world.ID,
		),
		slog.String("slug", world.Slug),
		slog.String("identity_id", p.IdentityID),
	)
	return world, "", false
}

// SetWorldCreation changes whether members may create worlds.
func (a *App) SetWorldCreation(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	value := r.PostFormValue("open")
	if value != "0" && value != "1" {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	if err := a.reg.SetWorldCreationOpen(r.Context(), p.IdentityID, value == "1"); err != nil {
		a.logger.Error("Failed to change world creation", slog.Any("error", err))
		a.renderAdmin(w, r, pages.AdminWorlds, "could not change world creation", "")
		return
	}
	a.logger.Info(
		"World creation changed",
		slog.Bool("open", value == "1"),
		slog.String("identity_id", p.IdentityID),
	)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// DeleteWorld deletes one world and nothing in the registry else.
func (a *App) DeleteWorld(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	slug := chi.URLParam(r, "slug")
	world, err := a.reg.GetWorldBySlug(r.Context(), slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Refuse new plays and turns before the runtime drains.
	if err := a.reg.SetWorldStatus(r.Context(), world.ID, registry.WorldDeleting); err != nil {
		a.logger.Error("Failed to mark a world deleting", slog.Any("error", err))
		a.renderAdmin(w, r, pages.AdminWorlds, "could not delete the world", "")
		return
	}
	if !a.evict(r.Context(), world.ID) {
		a.renderAdmin(w, r, pages.AdminWorlds, "could not delete the world", "")
		return
	}
	if err := a.worlds.Delete(r.Context(), p.IdentityID, world.ID); err != nil {
		a.logger.Error("Failed to delete a world", slog.Any("error", err))
		a.renderAdmin(w, r, pages.AdminWorlds, "could not delete the world", "")
		return
	}
	a.logger.Info(
		"World deleted",
		slog.String("world_id", world.ID),
		slog.String("slug", world.Slug),
	)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// RenameWorld changes a world's slug. The id and file stay, so posts,
// versions, state and play sessions survive; only the URL moves. A loaded
// runtime is updated in place, so queued posts and open streams survive too.
func (a *App) RenameWorld(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	slug := chi.URLParam(r, "slug")
	world, err := a.reg.GetWorldBySlug(r.Context(), slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	next := strings.TrimSpace(r.FormValue("slug"))
	if err := worlds.ValidateSlug(next); err != nil {
		a.renderAdmin(w, r, pages.AdminWorlds,
			"use 1 to 48 lowercase letters, digits or hyphens", "")
		return
	}
	if next == world.Slug {
		http.Redirect(w, r, "/admin/worlds/"+next+"/site", http.StatusSeeOther)
		return
	}
	if err := a.reg.RenameWorld(r.Context(), world.ID, next); err != nil {
		if errors.Is(err, registry.ErrWorldExists) {
			a.renderAdmin(w, r, pages.AdminWorlds, "that world name is not available", "")
			return
		}
		a.logger.Error("Failed to rename a world", slog.Any("error", err))
		a.renderAdmin(w, r, pages.AdminWorlds, "could not rename the world", "")
		return
	}
	a.setWorldSlug(world.ID, next)
	a.logger.Info("World renamed",
		slog.String("world_id", world.ID),
		slog.String("slug", next),
	)
	http.Redirect(w, r, "/admin/worlds/"+next+"/site", http.StatusSeeOther)
}
