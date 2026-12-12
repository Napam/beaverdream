package handlers

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// AppRouter is the management plane: login, account, invites, the lobby and
// every admin page. It mounts no world route.
func (a *App) AppRouter() *chi.Mux {
	router := chi.NewRouter()
	router.Use(middleware.Recoverer)
	router.Use(a.securityHeaders)

	beaverdream.SetupStatic(router)
	router.Get("/favicon.ico", favicon)

	router.Get("/login", a.LoginPage)
	router.Post("/login", a.Login)
	router.Get("/invite/{code}", a.InvitePage)
	router.Post("/invite/{code}", a.RedeemInvite)
	router.Get("/reset/{code}", a.ResetPasswordPage)
	router.Post("/reset/{code}", a.ResetPassword)

	router.Group(func(r chi.Router) {
		r.Use(a.requireApp)

		r.Get("/", a.Lobby)
		r.Post("/logout", a.Logout)
		r.Get("/account", a.Account)
		r.Post("/account/name", a.UpdateName)
		r.Post("/account/password", a.ChangePassword)
		r.Post("/account/logout-all", a.LogoutAll)
		r.Post("/account/tokens", a.CreateAPIToken)
		r.Post("/account/tokens/revoke", a.RevokeAPIToken)
		r.Post("/worlds/{slug}/play", a.PlayHandoff)
		r.Post("/worlds", a.CreateLobbyWorld)
		r.Post("/worlds/{slug}/upvote", a.UpvoteWorld)

		r.Group(func(ar chi.Router) {
			ar.Use(a.requireAppAdmin)
			ar.Get("/admin", a.AdminHome)
			ar.Get("/admin/invites", a.AdminInvites)
			ar.Get("/admin/accounts", a.AdminAccounts)
			ar.Get("/admin/model", a.AdminModel)
			ar.Get("/admin/settings", a.AdminSettings)
			ar.Post("/admin/worlds", a.CreateWorld)
			ar.Post("/admin/worlds/creation", a.SetWorldCreation)
			ar.Post("/admin/settings/limits", a.SetLimits)
			ar.Post("/admin/settings/budgets", a.SetBudgets)
			ar.Post("/admin/settings/turn", a.SetTurn)
			ar.Post("/admin/settings/effort", a.SetEffort)
			ar.Post("/admin/worlds/{slug}/delete", a.DeleteWorld)
			ar.Post("/admin/worlds/{slug}/rename", a.RenameWorld)
			ar.Post("/admin/invites", a.CreateInvite)
			ar.Post("/admin/invites/{id}/revoke", a.RevokeInvite)
			ar.Post("/admin/identities/{id}/promote", a.PromoteIdentity)
			ar.Post("/admin/identities/{id}/demote", a.DemoteIdentity)
			ar.Post("/admin/identities/{id}/password-reset", a.ResetIdentityPassword)
			ar.Post("/admin/identities/{id}/disable", a.DisableIdentity)
			ar.Get("/admin/worlds/{slug}", a.AdminWorldRoot)

			ar.Route("/admin/worlds/{slug}", func(wr chi.Router) {
				wr.Use(a.withWorldSlug)
				wr.Get("/", a.worldAdmin((*Handlers).Admin))
				wr.Get("/changesets", a.worldAdmin((*Handlers).AdminChangesets))
				wr.Get("/changesets/{id}", a.worldAdmin((*Handlers).AdminChangeset))
				wr.Get("/site", a.worldAdmin((*Handlers).AdminSite))
				wr.Get("/journal", a.worldAdmin((*Handlers).AdminJournal))
				wr.Post("/journal", a.worldAdmin((*Handlers).AdminJournal))
				wr.Post("/journal/{key}/clear", a.worldAdmin((*Handlers).ClearJournal))
				wr.Post("/holdings/{key}/clear", a.worldAdmin((*Handlers).ClearHoldings))
				wr.Get("/live", a.worldAdmin((*Handlers).AdminLive))
				wr.Post("/changeset", a.worldAdmin((*Handlers).SendInstruction))
				wr.Post("/retry/{id}", a.worldAdmin((*Handlers).RetryTurn))
				wr.Post("/stop/{id}", a.worldAdmin((*Handlers).StopTurn))
				wr.Post("/undo", a.worldAdmin((*Handlers).UndoLast))
				wr.Post("/heal", a.worldAdmin((*Handlers).HealSite))
				wr.Post("/versions/{id}/restore", a.worldAdmin((*Handlers).RestoreVersion))
				wr.Post("/publish", a.worldAdmin((*Handlers).PublishPage))
				wr.Post("/reset", a.worldAdmin((*Handlers).ResetWorld))
			})
		})
	})

	return router
}

// PlayRouter is the play plane. It mounts no login, invite, lobby or admin
// route, and every play path lives under one world's slug.
func (a *App) PlayRouter() *chi.Mux {
	router := chi.NewRouter()
	router.Use(middleware.Recoverer)

	beaverdream.SetupStatic(router)
	router.Get("/favicon.ico", favicon)
	router.Get("/handoff", a.ExchangeHandoff)
	router.Get("/", a.gate)

	router.Group(func(r chi.Router) {
		r.Use(a.requirePlay)
		r.Get("/worlds/{slug}", a.RedirectWorld)
		r.Route("/worlds/{slug}", func(wr chi.Router) {
			wr.Use(a.withWorldSlug)
			wr.Get("/", a.worldPlay((*Handlers).Index))
			wr.Get("/live", a.worldPlay((*Handlers).Live))
			wr.Get("/progress", a.worldPlay((*Handlers).Progress))
			wr.Post("/progress/retry", a.worldPlay((*Handlers).RetryProgress))
			wr.Post("/posts", a.worldPlay((*Handlers).CreatePost))
			wr.Get("/version", a.worldPlay((*Handlers).Version))
			wr.Get("/state", a.worldPlay((*Handlers).State))
			wr.Post("/state/{key}", a.worldPlay((*Handlers).SetState))
			wr.Get("/journal/{key}", a.worldPlay((*Handlers).JournalRead))
			wr.Post("/journal/{key}", a.worldPlay((*Handlers).JournalAppend))
			wr.Post("/errors", a.worldPlay((*Handlers).ClientError))
			wr.Get("/budget", a.worldPlay((*Handlers).Budget))
		})
	})

	// Any other play path is the gate when anonymous and a 404 when signed
	// in; nothing falls through to a code-owned page at the root.
	router.NotFound(a.playNotFound)
	return router
}

func (a *App) playNotFound(w http.ResponseWriter, r *http.Request) {
	if _, err := a.authenticatePlay(r); err == nil {
		http.NotFound(w, r)
		return
	}
	// A world path still gets the gate; an app-only path is simply not here.
	if strings.HasPrefix(r.URL.Path, "/worlds/") {
		a.gate(w, r)
		return
	}
	http.NotFound(w, r)
}

func favicon(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, webmaster.FaviconPath, http.StatusMovedPermanently)
}

// worldPlay adapts a world handler to an HTTP handler.
func (a *App) worldPlay(fn func(*Handlers, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := a.worldHandler(r)
		if h == nil {
			http.NotFound(w, r)
			return
		}
		fn(h, w, r)
	}
}

func (a *App) worldAdmin(fn func(*Handlers, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return a.worldPlay(fn)
}

func (a *App) worldHandler(r *http.Request) *Handlers {
	if rt := worldFrom(r); rt != nil {
		return rt.h
	}
	return nil
}

// AdminWorldRoot sends the world admin mount to its trailing-slash page.
func (a *App) AdminWorldRoot(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	target := "/admin/worlds/" + url.PathEscape(slug) + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

// RedirectWorld sends /worlds/{slug} to the trailing-slash page so relative
// model links resolve inside the world.
func (a *App) RedirectWorld(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	http.Redirect(w, r, "/worlds/"+url.PathEscape(slug)+"/", http.StatusMovedPermanently)
}

func (a *App) renderApp(w http.ResponseWriter, r *http.Request, component templ.Component) {
	a.renderAppStatus(w, r, component, http.StatusOK)
}

func (a *App) renderAppStatus(
	w http.ResponseWriter,
	r *http.Request,
	component templ.Component,
	status int,
) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if err := component.Render(r.Context(), w); err != nil {
		a.logger.Error("Failed to render an app page", slog.Any("error", err))
	}
}
