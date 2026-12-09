package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/lib/webmaster/skills"
	"github.com/Napam/beaverdream/lib/worlds"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/starfederation/datastar-go/datastar"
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

// LoginPage shows the app sign-in form.
func (a *App) LoginPage(w http.ResponseWriter, r *http.Request) {
	if p, err := a.authenticateApp(r); err == nil && p != nil && !p.API {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	notice := ""
	if r.URL.Query().Get("reset") != "" {
		notice = "password changed. sign in with the new one."
	} else if r.URL.Query().Get("session") == "ended" {
		notice = "your session ended. sign in again."
	}
	a.renderLogin(w, r, r.URL.Query().Get("next"), "", notice)
}

// safeNext returns a local path to send the browser to after a successful
// sign-in, or "/" for anything that could land on another origin. A prefix
// check alone lets "/\evil.com" through, and a browser turns that backslash
// into a slash. Parse the value, and refuse a second leading slash, a
// backslash, a control character or any scheme, host or user info.
func safeNext(raw string) string {
	if !strings.HasPrefix(raw, "/") {
		return "/"
	}
	if len(raw) > 1 && (raw[1] == '/' || raw[1] == '\\') {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	if hasUnsafeRune(raw) || hasUnsafeRune(u.Path) {
		return "/"
	}
	return raw
}

// hasUnsafeRune reports a backslash or a control character. A backslash is
// checked after parsing too, so "%5C" cannot smuggle one past.
func hasUnsafeRune(value string) bool {
	for _, r := range value {
		if r == '\\' || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func (a *App) renderLogin(
	w http.ResponseWriter,
	r *http.Request,
	next, failed, notice string,
) {
	next = safeNext(next)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if failed != "" {
		w.WriteHeader(http.StatusUnauthorized)
	}
	_ = pages.AppLogin(next, failed, notice, a.loginURL(r), a.cfg.Config.DatastarSrc).
		Render(r.Context(), w)
}

// duplicateAppCookiesNotice is the login page's refusal when the guarded routes
// see more than one app cookie. The browser cannot choose which one the server
// reads, so nothing may be processed until the visitor clears them.
const duplicateAppCookiesNotice = "this browser has more than one sign-in cookie " +
	"for this site. clear this site's cookies and try again."

// signedInPage answers a sign-in or invite request from a browser whose app
// cookie already authenticates. Those routes cannot do anything useful for a
// signed-in visitor, and the invite POST would otherwise trade one account for
// another without proof. Only the cookie counts: a bearer header cannot be set
// by a form, and it must not decide what a browser sees.
//
// More than one app cookie is a shadow, not a signed-out browser: proceeding
// would let the write replace the real session. Zero cookies, or one that does
// not authenticate, still proceeds so an expired or revoked cookie is not a
// lockout.
func (a *App) signedInPage(w http.ResponseWriter, r *http.Request) bool {
	if appCookieCount(r, a.appCookieName()) > 1 {
		a.logger.Warn("Sign-in route refused for conflicting cookies",
			slog.String("route", logRoute(r)),
		)
		a.renderLogin(w, r, "/", duplicateAppCookiesNotice, "")
		return true
	}
	p, err := a.authenticateAppCookie(r)
	if err != nil {
		return false
	}
	a.logger.Warn("Sign-in route refused for a signed-in browser",
		slog.String("route", logRoute(r)),
		slog.String("identity_id", p.IdentityID),
	)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = pages.AppSignedIn(p.DisplayName, p.CSRFToken).Render(r.Context(), w)
	return true
}

// Login verifies a password and sets an app session.
func (a *App) Login(w http.ResponseWriter, r *http.Request) {
	if a.signedInPage(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	next := r.FormValue("next")
	identity, _, token, err := a.reg.Login(
		r.Context(),
		r.FormValue("username"),
		r.FormValue("password"),
	)
	if err != nil {
		if errors.Is(err, registry.ErrInvalidCredentials) {
			a.renderLogin(w, r, next, "wrong username or password", "")
			return
		}
		a.logger.Error("Failed to sign in", slog.Any("error", err))
		http.Error(w, "Could not sign in", http.StatusInternalServerError)
		return
	}
	a.setAppSession(w, token, a.cfg.Config.AppSessionTTL)
	next = safeNext(next)
	a.logger.Info("Identity signed in", slog.String("identity_id", identity.ID))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// ResetPasswordPage shows the form behind a one-time reset link. A GET never
// consumes the code, and every unusable code gets the same page.
func (a *App) ResetPasswordPage(w http.ResponseWriter, r *http.Request) {
	code := chi.URLParam(r, "code")
	valid, err := a.reg.PasswordResetValid(r.Context(), code)
	if err != nil {
		a.logger.Error("Failed to read a password reset", slog.Any("error", err))
		http.Error(w, "Could not open the link", http.StatusInternalServerError)
		return
	}
	a.renderResetPassword(w, r, code, "", valid)
}

// ResetPassword consumes a reset link and sets the chosen password.
func (a *App) ResetPassword(w http.ResponseWriter, r *http.Request) {
	code := chi.URLParam(r, "code")
	valid, err := a.reg.PasswordResetValid(r.Context(), code)
	if err != nil {
		a.logger.Error("Failed to read a password reset", slog.Any("error", err))
		http.Error(w, "Could not open the link", http.StatusInternalServerError)
		return
	}
	if !valid {
		a.renderResetPassword(w, r, code, "", false)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	password := r.FormValue("password")
	switch {
	case r.FormValue("confirm") != password:
		a.renderResetPassword(w, r, code, "the passwords do not match", true)
		return
	case len(password) > 1024:
		a.renderResetPassword(w, r, code, "passwords can be at most 1 kilobyte.", true)
		return
	case registry.ValidatePassword(password) != nil:
		a.renderResetPassword(w, r, code, "passwords need at least 8 characters.", true)
		return
	}
	identityID, err := a.reg.ResetPassword(r.Context(), code, password)
	switch {
	case errors.Is(err, registry.ErrResetInvalid):
		a.renderResetPassword(w, r, code, "", false)
		return
	case err != nil:
		a.logger.Error("Failed to reset a password", slog.Any("error", err))
		http.Error(w, "Could not reset the password", http.StatusInternalServerError)
		return
	}
	a.cancelIdentityStreams(identityID)
	a.logger.Info("Password reset", slog.String("identity_id", identityID))
	http.Redirect(w, r, "/login?reset=1", http.StatusSeeOther)
}

func (a *App) renderResetPassword(
	w http.ResponseWriter,
	r *http.Request,
	code, message string,
	valid bool,
) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if !valid {
		w.WriteHeader(http.StatusBadRequest)
		_ = pages.AppResetInvalid().Render(r.Context(), w)
		return
	}
	if message != "" {
		w.WriteHeader(http.StatusBadRequest)
	}
	_ = pages.AppResetPassword(code, message).Render(r.Context(), w)
}

// Logout revokes this app session and forgets the app cookie. Play sessions
// stay, because a world runs in a different browser context.
func (a *App) Logout(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	if p != nil && !p.API {
		if err := a.reg.RevokeSession(r.Context(), p.SessionToken); err != nil {
			a.logger.Warn("Failed to revoke an app session", slog.Any("error", err))
		}
		a.cancelSessionStreams(p.SessionHash)
	}
	a.clearSessionCookie(w, a.appCookieName())
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// InvitePage shows the redemption form. A GET never spends a use.
func (a *App) InvitePage(w http.ResponseWriter, r *http.Request) {
	if a.signedInPage(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = pages.AppInvite("", "", "").Render(r.Context(), w)
}

// RedeemInvite creates an account and a first app session. Every code failure
// answers the same status and body; a bad form value says what is wrong, so a
// short password does not read as a dead invite.
func (a *App) RedeemInvite(w http.ResponseWriter, r *http.Request) {
	if a.signedInPage(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	code := chi.URLParam(r, "code")
	username := r.FormValue("username")
	displayName := r.FormValue("display_name")
	fail := func(message string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusBadRequest)
		_ = pages.AppInvite(message, username, displayName).Render(r.Context(), w)
	}
	cleanName, err := registry.CleanUsername(username)
	if err != nil {
		fail("usernames are 3 to 32 characters and start with a letter or digit. " +
			"dots, dashes and underscores go after that.")
		return
	}
	if err := registry.ValidatePassword(r.FormValue("password")); err != nil {
		fail("passwords need at least 8 characters.")
		return
	}
	// This public endpoint cannot revoke a cookie session without CSRF. A
	// successful redemption replaces the cookie but leaves the old session.
	identity, _, token, err := a.reg.RedeemInvite(
		r.Context(), code,
		cleanName,
		r.FormValue("password"),
		displayName,
	)
	if err != nil {
		switch {
		case errors.Is(err, registry.ErrUsernameTaken):
			fail("that username is taken. pick another.")
		case errors.Is(err, registry.ErrInviteInvalid):
			fail("that invite cannot be used.")
		default:
			a.logger.Error("Failed to redeem an invite", slog.Any("error", err))
			fail("could not create the account. try again.")
		}
		return
	}
	a.setAppSession(w, token, a.cfg.Config.AppSessionTTL)
	a.logger.Info("Invite redeemed", slog.String("identity_id", identity.ID))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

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

// PlayHandoff mints a single-use code bound to the identity, login and world,
// then sends the browser to the play port.
func (a *App) PlayHandoff(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	slug := chi.URLParam(r, "slug")
	world, err := a.reg.GetWorldBySlug(r.Context(), slug)
	if err != nil || world.Status != registry.WorldReady {
		http.NotFound(w, r)
		return
	}
	code, _, err := a.reg.CreateHandoff(
		r.Context(),
		p.IdentityID,
		p.LoginID,
		p.SessionHash,
		world.ID,
	)
	if err != nil {
		if errors.Is(err, registry.ErrSessionInvalid) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		a.logger.Error("Failed to create a handoff", slog.Any("error", err))
		http.Error(w, "Could not open the world", http.StatusInternalServerError)
		return
	}
	target := playOrigin(r, a.cfg.Config) + "/handoff?code=" + url.QueryEscape(code)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// handoffRefusal explains a refused cross-identity exchange on the gate. The
// ordinary gate says nothing here, so a refusal is never mistaken for "sign
// in first".
const handoffRefusal = "this browser is already entered as another visitor. " +
	"clear this site's cookies or use a private window, then press enter again."

// ExchangeHandoff spends a code, sets the play cookie and drops the code from
// the URL. A code alone cannot replace the browser's current play identity: if
// a valid play session belongs to another identity, the exchange is refused and
// the session it just minted is revoked. A request with more than one play
// cookie is refused the same way, so a shadow cookie cannot turn the check into
// "no session" and reopen the crossing.
//
// Trade-off, accepted: a person who switches app accounts and re-enters the
// same world in one browser is refused until they clear the play cookie. That
// is the cost of binding the exchange to the browser's current play identity.
func (a *App) ExchangeHandoff(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	refuse := func(notice string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = pages.AppGate(appOrigin(r, a.cfg.Config)+"/login", notice).Render(r.Context(), w)
	}
	// Duplicates first: after the session fix authenticatePlay cannot tell them
	// from no session, and "no session" would let the exchange through.
	if a.playCookieCount(r) > 1 {
		refuse("")
		return
	}
	identity, _, token, worldID, err := a.reg.ExchangeHandoff(r.Context(), code)
	if err != nil {
		refuse("")
		return
	}
	if current, err := a.authenticatePlay(r); err == nil && current.IdentityID != identity.ID {
		if err := a.reg.RevokeSession(r.Context(), token); err != nil {
			a.logger.Warn("Failed to revoke a refused play session", slog.Any("error", err))
		}
		refuse(handoffRefusal)
		return
	}
	a.setPlaySession(w, token, a.cfg.Config.PlaySessionTTL)
	world, err := a.reg.GetWorld(r.Context(), worldID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a.logger.Info("Play session opened",
		slog.String("identity_id", identity.ID),
		slog.String("world_id", worldID),
	)
	http.Redirect(w, r, "/worlds/"+url.PathEscape(world.Slug)+"/", http.StatusSeeOther)
}

// playCookieCount counts every cookie of the mode's play name, duplicates
// included.
func (a *App) playCookieCount(r *http.Request) int {
	count := 0
	for _, cookie := range r.Cookies() {
		if cookie.Name == a.playCookieName() {
			count++
		}
	}
	return count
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

// Account is the app account page.
func (a *App) Account(w http.ResponseWriter, r *http.Request) {
	notice := ""
	if r.URL.Query().Get("password") == "changed" {
		notice = "password changed. you're signed out everywhere else, including worlds open in this browser."
	}
	a.renderAccount(w, r, "", notice, "")
}

func (a *App) renderAccount(
	w http.ResponseWriter,
	r *http.Request,
	token, notice, passwordErr string,
) {
	p := principalFrom(r)
	identity, err := a.reg.GetIdentity(r.Context(), p.IdentityID)
	if errors.Is(err, registry.ErrNotFound) {
		a.clearSessionCookie(w, a.appCookieName())
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err != nil {
		a.logger.Error("Failed to read account", slog.Any("error", err))
		http.Error(w, "Could not load the account", http.StatusInternalServerError)
		return
	}
	view := pages.AppView{
		Name:          p.DisplayName,
		Admin:         p.Admin,
		CSRF:          p.CSRFToken,
		NewAPIToken:   token,
		Username:      identity.Username,
		Notice:        notice,
		PasswordError: passwordErr,
	}
	switch {
	case p.Scope != registry.ScopeApp:
		view.PasswordNote = "sign in with a browser to change your password."
	case p.IdentityID == registry.SystemAdminID:
		view.PasswordSystemAdmin = true
	case identity.Username == "":
		view.PasswordNote = "this account does not use a password to sign in."
	default:
		view.PasswordEditable = true
	}
	status := http.StatusOK
	if passwordErr != "" {
		status = http.StatusBadRequest
	}
	a.renderAppStatus(w, r, pages.AppAccount(view), status)
}

// ChangePassword keeps this app session and signs out every other session.
func (a *App) ChangePassword(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	if p.Scope != registry.ScopeApp || p.IdentityID == registry.SystemAdminID {
		http.Error(w, "Password changes require a non-system browser account", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	current, next := r.PostFormValue("current_password"), r.PostFormValue("new_password")
	message := ""
	switch {
	case next != r.PostFormValue("confirm_password"):
		message = "the new passwords do not match."
	case len(next) > 1024:
		message = "the new password is too long."
	case len(next) < 8:
		message = "the new password needs at least 8 characters."
	}
	if message != "" {
		a.renderAccount(w, r, "", "", message)
		return
	}
	revoked, err := a.reg.ChangePassword(
		r.Context(),
		p.IdentityID,
		p.LoginID,
		p.SessionHash,
		current,
		next,
	)
	switch {
	case errors.Is(err, registry.ErrInvalidCredentials):
		a.renderAccount(w, r, "", "", "that is not your current password.")
		return
	case errors.Is(err, registry.ErrForbidden):
		http.Error(w, "Password change refused", http.StatusForbidden)
		return
	case errors.Is(err, registry.ErrSessionInvalid):
		a.clearSessionCookie(w, a.appCookieName())
		http.Redirect(w, r, "/login?session=ended", http.StatusSeeOther)
		return
	case err != nil:
		a.logger.Error("Failed to change password", slog.Any("error", err))
		http.Error(w, "Could not change the password", http.StatusInternalServerError)
		return
	}
	for _, hash := range revoked {
		a.cancelSessionStreams(hash)
	}
	a.logger.Info("Password changed", slog.String("identity_id", p.IdentityID))
	http.Redirect(w, r, "/account?password=changed#password-notice", http.StatusSeeOther)
}

// UpdateName changes the display name every world reads.
func (a *App) UpdateName(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	name := registry.CleanDisplayName(r.FormValue("display_name"), p.DisplayName)
	if err := a.reg.SetDisplayName(r.Context(), p.IdentityID, name); err != nil {
		a.logger.Error("Failed to set the display name", slog.Any("error", err))
		http.Error(w, "Could not save the name", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// LogoutAll revokes every session of the identity, closes every stream in
// every loaded world and forgets both cookies.
func (a *App) LogoutAll(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	if err := a.reg.RevokeAllSessions(r.Context(), p.IdentityID); err != nil {
		a.logger.Error("Failed to revoke every session", slog.Any("error", err))
		http.Error(w, "Could not sign out", http.StatusInternalServerError)
		return
	}
	a.cancelIdentityStreams(p.IdentityID)
	a.clearSessionCookie(w, a.appCookieName())
	a.clearSessionCookie(w, a.playCookieName())
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// CreateAPIToken mints an admin script token and shows it once.
func (a *App) CreateAPIToken(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	_, token, err := a.reg.CreateAPIToken(
		r.Context(), p.IdentityID, p.LoginID, p.SessionHash,
	)
	if err != nil {
		if errors.Is(err, registry.ErrForbidden) {
			http.Error(w, "Only an admin may mint a token", http.StatusForbidden)
			return
		}
		if errors.Is(err, registry.ErrSessionInvalid) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		a.logger.Error("Failed to mint an api token", slog.Any("error", err))
		http.Error(w, "Could not create a token", http.StatusInternalServerError)
		return
	}
	a.renderAccount(w, r, token, "", "")
}

// RevokeAPIToken revokes a token by its raw value.
func (a *App) RevokeAPIToken(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(r.FormValue("token"))
	if token != "" {
		_, session, err := a.reg.Authenticate(r.Context(), token, registry.ScopeAPI)
		if err == nil {
			if err := a.reg.RevokeAPIToken(r.Context(), token); err != nil {
				a.logger.Warn("Failed to revoke an api token", slog.Any("error", err))
			} else {
				a.cancelSessionStreams(session.Hash)
			}
		}
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// AdminHome shows the world list, the admin's landing page.
func (a *App) AdminHome(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminWorlds, "", "")
}

// AdminInvites shows the invite list and the create form. Creating an invite
// POSTs to the same path.
func (a *App) AdminInvites(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminInvites, "", "")
}

// AdminAccounts shows the accounts and their disable buttons.
func (a *App) AdminAccounts(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminAccounts, "", "")
}

// AdminModel shows the skills and tools the webmaster can load and call.
func (a *App) AdminModel(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminModel, "", "")
}

// AdminSettings shows the settings an admin can change.
func (a *App) AdminSettings(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminSettings, "", "")
}

func (a *App) renderAdmin(w http.ResponseWriter, r *http.Request, section, message, token string) {
	view, ok := a.adminView(r, section, message, "", token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	a.renderApp(w, r, pages.AppAdmin(view))
}

func (a *App) renderAdminWith(
	w http.ResponseWriter,
	r *http.Request,
	section string,
	extra pages.AppView,
) {
	view, ok := a.adminView(
		r, section, "", extra.NewPasswordResetLink, extra.NewAPIToken,
	)
	if !ok {
		http.NotFound(w, r)
		return
	}
	view.NewPasswordResetFor = extra.NewPasswordResetFor
	a.renderApp(w, r, pages.AppAdmin(view))
}

func (a *App) adminView(
	r *http.Request,
	section, message, resetLink, token string,
) (pages.AppView, bool) {
	p := principalFrom(r)
	if p == nil {
		return pages.AppView{}, false
	}
	view := pages.AppView{
		Name:                 p.DisplayName,
		Admin:                p.Admin,
		CSRF:                 p.CSRFToken,
		AdminSection:         section,
		Error:                message,
		NewPasswordResetLink: resetLink,
		NewAPIToken:          token,
	}
	worldRows, err := a.reg.ListWorlds(r.Context())
	if err != nil {
		a.logger.Error("Failed to list worlds", slog.Any("error", err))
	}
	invites, err := a.reg.ListInvites(r.Context(), p.IdentityID)
	if err != nil {
		a.logger.Error("Failed to list invites", slog.Any("error", err))
	}
	origin := appOrigin(r, a.cfg.Config)
	for _, invite := range invites {
		link := ""
		if invite.Code != "" {
			link = origin + pages.InvitePath(invite.Code)
		}
		view.Invites = append(view.Invites, pages.AppInviteRow{
			ID:        invite.ID,
			Link:      link,
			Label:     invite.Label,
			MaxUses:   invite.MaxUses,
			Uses:      invite.Uses,
			ExpiresAt: invite.ExpiresAt,
			Revoked:   invite.RevokedAt != nil,
			CreatedAt: invite.CreatedAt,
		})
	}
	identities, err := a.reg.ListIdentities(r.Context(), p.IdentityID)
	if err != nil {
		a.logger.Error("Failed to list identities", slog.Any("error", err))
	}
	for _, identity := range identities {
		view.Identities = append(view.Identities, pages.AppIdentity{
			ID:          identity.ID,
			DisplayName: identity.DisplayName,
			Username:    identity.Username,
			Disabled:    identity.Disabled(),
			Admin:       identity.Admin,
			SystemAdmin: identity.ID == registry.SystemAdminID,
			CreatedAt:   identity.CreatedAt,
		})
	}
	creators := make(map[string]registry.Identity, len(identities))
	for _, identity := range identities {
		creators[identity.ID] = identity
	}
	for _, world := range worldRows {
		row := appWorld(world, r, a.cfg.Config)
		creator := creators[world.CreatedBy]
		row.CreatorName, row.CreatorUsername = creator.DisplayName, creator.Username
		view.Worlds = append(view.Worlds, row)
	}
	view.Worlds = a.attachWorldHealth(r.Context(), view.Worlds)
	view.WorldCreationOpen, err = a.reg.WorldCreationOpen(r.Context())
	view.WorldCreationKnown = err == nil
	if err != nil {
		a.logger.Error("Failed to read world creation", slog.Any("error", err))
	}
	if section == pages.AdminSettings {
		limits, fromSetting := effectiveLimits(r.Context(), a.reg, a.cfg.Config, a.logger)
		view.Limits = pages.AppLimits{
			CompactTokens: limits.CompactTokens,
			DefaultTokens: a.cfg.Config.defaultCompactTokens(),
			FromSetting:   fromSetting,
			PageBytes:     limits.PageBytes,
			LogRunes:      limits.LogRunes,
			MinTokens:     registry.MinCompactAfterTokens,
			MaxTokens:     registry.MaxCompactAfterTokens,
		}
		a.fillSettingsView(r, &view)
	}
	if section == pages.AdminModel {
		if runner := a.newRunner(); runner != nil {
			view.ModelName = runner.Model()
		}
		for _, skill := range skills.All {
			view.Skills = append(view.Skills, pages.AppSkill{
				Name:    skill.Name,
				Summary: skill.Summary,
				Body:    skill.Body,
			})
		}
		for _, tool := range webmaster.Tools() {
			view.Tools = append(view.Tools, pages.AppTool{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.Parameters,
			})
		}
	}
	return view, true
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

// overrideOn reports one field's toggle from a settings post. The form
// always submits field_override_present=1 and submits field_override=1 only
// when checked. A post without the marker is a legacy client and keeps the
// old save behavior (toggle on).
func overrideOn(r *http.Request, field string) bool {
	if _, present := r.PostForm[field+"_override_present"]; !present {
		return true
	}
	return r.PostFormValue(field+"_override") == "1"
}

// SetLimits saves the compaction budget when its override is on, or clears
// the row when it is off so the default applies again. The page cap and the
// room log budget follow from it.
func (a *App) SetLimits(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	var err error
	if !overrideOn(r, "tokens") {
		err = a.reg.ClearCompactAfterTokens(r.Context(), p.IdentityID)
	} else {
		tokens, parseErr := strconv.Atoi(strings.TrimSpace(r.PostFormValue("tokens")))
		if parseErr != nil {
			err = registry.ErrCompactAfterTokensRange
		} else {
			err = a.reg.SetCompactAfterTokens(r.Context(), p.IdentityID, tokens)
		}
	}
	switch {
	case errors.Is(err, registry.ErrCompactAfterTokensRange):
		a.settingsAnswer(w, r, fmt.Sprintf(
			"enter a whole number of tokens from %d to %d.",
			registry.MinCompactAfterTokens, registry.MaxCompactAfterTokens,
		))
		return
	case err != nil:
		a.logger.Error("Failed to change the compaction budget", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the limits")
		return
	}
	a.logger.Info("Compaction budget changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

// envTurnDefaults are the env values behind the turn cards: Config first,
// then the runner the app builds worlds with.
func (a *App) envTurnDefaults() (rounds, output int, effort, model string) {
	rounds, output = a.cfg.Config.TurnMaxRounds, a.cfg.Config.MaxOutputTokens
	effort, effortSet := a.cfg.Config.ReasoningEffort, a.cfg.Config.ReasoningEffortSet
	if runner := a.newRunner(); runner != nil {
		model = runner.Model()
		if rounds == 0 {
			rounds = runner.MaxRounds()
		}
		if !effortSet {
			effort = runner.Effort()
		}
	}
	if output == 0 {
		output = webmaster.DefaultMaxOutputTokens()
	}
	return rounds, output, effort, model
}

// fillSettingsView reads the stored budget, turn and effort settings for the
// settings tab. A failed read is logged and the env value shows.
func (a *App) fillSettingsView(r *http.Request, view *pages.AppView) {
	ctx := r.Context()
	budgets := pages.AppBudgets{
		Identity:    a.cfg.Budget.Identity,
		IdentityEnv: a.cfg.Budget.Identity,
		Global:      a.cfg.Budget.Global,
		GlobalEnv:   a.cfg.Budget.Global,
		MaxTokens:   registry.MaxDailyTokens,
	}
	if v, ok, err := a.reg.DailyTokensIdentity(ctx); err != nil {
		a.logger.Error("Failed to read the per-identity budget", slog.Any("error", err))
	} else if ok {
		budgets.Identity, budgets.IdentityFromSetting = v, true
	}
	if v, ok, err := a.reg.DailyTokensGlobal(ctx); err != nil {
		a.logger.Error("Failed to read the global budget", slog.Any("error", err))
	} else if ok {
		budgets.Global, budgets.GlobalFromSetting = v, true
	}
	view.Budgets = budgets

	roundsEnv, outputEnv, effortEnv, modelName := a.envTurnDefaults()
	view.ModelName = modelName
	turn := pages.AppTurn{
		Rounds:          roundsEnv,
		RoundsEnv:       roundsEnv,
		OutputTokens:    outputEnv,
		OutputEnv:       outputEnv,
		MinRounds:       registry.MinTurnMaxRounds,
		MaxRounds:       registry.MaxTurnMaxRounds,
		MinOutputTokens: registry.MinLLMMaxOutputTokens,
		MaxOutputTokens: registry.MaxLLMMaxOutputTokens,
	}
	if v, ok, err := a.reg.TurnMaxRounds(ctx); err != nil {
		a.logger.Error("Failed to read rounds per turn", slog.Any("error", err))
	} else if ok {
		turn.Rounds, turn.RoundsFromSetting = v, true
	}
	if v, ok, err := a.reg.LLMMaxOutputTokens(ctx); err != nil {
		a.logger.Error("Failed to read max output tokens", slog.Any("error", err))
	} else if ok {
		turn.OutputTokens, turn.OutputFromSetting = v, true
	}
	view.Turn = turn

	effort := pages.AppEffort{Value: effortEnv, Env: effortEnv}
	if v, ok, err := a.reg.ReasoningEffort(ctx); err != nil {
		a.logger.Error("Failed to read reasoning effort", slog.Any("error", err))
	} else if ok {
		effort.Value, effort.FromSetting = v, true
	}
	for _, value := range registry.ReasoningEfforts {
		effort.Options = append(effort.Options, pages.AppEffortOption{
			Value:    value,
			Label:    pages.EffortWord(value),
			Selected: value == effort.Value,
		})
	}
	view.Effort = effort
}

// settingsAnswer answers a settings save. A Datastar request gets the
// settings body patched in place, with message as its error when set. A
// plain request keeps the redirect on success and the whole page on refusal.
func (a *App) settingsAnswer(w http.ResponseWriter, r *http.Request, message string) {
	if !isDatastar(r) {
		if message == "" {
			http.Redirect(w, r, "/admin/settings", http.StatusSeeOther)
			return
		}
		a.renderAdmin(w, r, pages.AdminSettings, message, "")
		return
	}
	view, ok := a.adminView(r, pages.AdminSettings, message, "", "")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var b strings.Builder
	if err := pages.AppAdminBody(view).Render(r.Context(), &b); err != nil {
		a.logger.Error("Failed to render the settings page", slog.Any("error", err))
		http.Error(w, "Could not render the settings page", http.StatusInternalServerError)
		return
	}
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElements(
		b.String(),
		datastar.WithSelectorID("app-admin"),
		datastar.WithModeOuter(),
	); err != nil {
		// The SSE stream is already open with a 200, so this cannot change
		// the status. Log it at error level so the save is not silent.
		a.logger.Error(
			"Failed to patch the settings page",
			slog.Any("error", err),
			slog.String("path", r.URL.Path),
		)
	}
}

func wholeNumber(value string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	return n, err == nil
}

// SetBudgets applies each daily budget's override toggle: on stores the
// value, off clears the row so its env value applies again and ignores the
// submitted input. Only on-fields are validated, and an invalid on-field
// refuses the whole post before anything changes.
func (a *App) SetBudgets(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	identity, okIdentity := wholeNumber(r.PostFormValue("identity_tokens"))
	if !okIdentity {
		identity = -1
	}
	global, okGlobal := wholeNumber(r.PostFormValue("global_tokens"))
	if !okGlobal {
		global = -1
	}
	err := a.reg.SetDailyBudgets(
		r.Context(),
		p.IdentityID,
		identity,
		!overrideOn(r, "identity_tokens"),
		global,
		!overrideOn(r, "global_tokens"),
	)
	switch {
	case errors.Is(err, registry.ErrDailyTokensRange):
		a.settingsAnswer(w, r, fmt.Sprintf(
			"enter a whole number of tokens: 0 (unlimited) or 1 to %d.",
			registry.MaxDailyTokens,
		))
		return
	case err != nil:
		a.logger.Error("Failed to change the daily budgets", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the budgets")
		return
	}
	a.logger.Info("Daily budgets changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

// SetTurn applies the rounds and output toggles: on stores the value, off
// clears the row and ignores the submitted input. Only on-fields are
// validated, and an invalid on-field refuses the whole post.
func (a *App) SetTurn(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	rounds, okRounds := wholeNumber(r.PostFormValue("rounds"))
	if !okRounds {
		rounds = -1
	}
	output, okOutput := wholeNumber(r.PostFormValue("output_tokens"))
	if !okOutput {
		output = -1
	}
	err := a.reg.SetTurnSettings(
		r.Context(),
		p.IdentityID,
		int(rounds),
		!overrideOn(r, "rounds"),
		int(output),
		!overrideOn(r, "output_tokens"),
	)
	switch {
	case errors.Is(err, registry.ErrTurnMaxRoundsRange),
		errors.Is(err, registry.ErrLLMMaxOutputTokensRange):
		a.settingsAnswer(w, r, fmt.Sprintf(
			"enter whole rounds from %d to %d and whole output tokens from %d to %d.",
			registry.MinTurnMaxRounds, registry.MaxTurnMaxRounds,
			registry.MinLLMMaxOutputTokens, registry.MaxLLMMaxOutputTokens,
		))
		return
	case err != nil:
		a.logger.Error("Failed to change the turn settings", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the turn settings")
		return
	}
	a.logger.Info("Turn settings changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

// SetEffort applies the effort toggle: on stores the value ("" is the
// provider default, an explicit override), off clears the row so the env
// value applies and ignores the submitted input.
func (a *App) SetEffort(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	var err error
	if !overrideOn(r, "effort") {
		err = a.reg.ClearReasoningEffort(r.Context(), p.IdentityID)
	} else {
		err = a.reg.SetReasoningEffort(r.Context(), p.IdentityID, r.PostFormValue("effort"))
	}
	switch {
	case errors.Is(err, registry.ErrReasoningEffortRange):
		a.settingsAnswer(w, r, "pick a reasoning effort from the list.")
		return
	case err != nil:
		a.logger.Error("Failed to change the reasoning effort", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the reasoning effort")
		return
	}
	a.logger.Info("Reasoning effort changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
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

// CreateInvite makes a single-use or multi-use code. The link stays in the list.
func (a *App) CreateInvite(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	uses, _ := strconv.Atoi(r.FormValue("max_uses"))
	if uses <= 0 {
		uses = 1
	}
	if _, _, err := a.reg.CreateInvite(r.Context(), p.IdentityID, registry.InviteParams{
		Label:   r.FormValue("label"),
		MaxUses: uses,
	}); err != nil {
		a.logger.Error("Failed to create an invite", slog.Any("error", err))
		a.renderAdmin(w, r, pages.AdminInvites, "could not create the invite", "")
		return
	}
	a.renderAdmin(w, r, pages.AdminInvites, "", "")
}

// RevokeInvite stops future redemptions and leaves the identity untouched.
func (a *App) RevokeInvite(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	if err := a.reg.RevokeInvite(r.Context(), p.IdentityID, chi.URLParam(r, "id")); err != nil &&
		!errors.Is(err, registry.ErrNotFound) {
		a.logger.Warn("Failed to revoke an invite", slog.Any("error", err))
	}
	http.Redirect(w, r, "/admin/invites", http.StatusSeeOther)
}

// PromoteIdentity gives one account the ADMIN role.
func (a *App) PromoteIdentity(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "id")
	if err := a.reg.GrantAdmin(r.Context(), p.IdentityID, id); err != nil {
		a.logger.Warn("Failed to promote an identity", slog.Any("error", err))
	}
	http.Redirect(w, r, "/admin/accounts", http.StatusSeeOther)
}

// DemoteIdentity removes the ADMIN role. The system admin keeps it.
func (a *App) DemoteIdentity(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "id")
	if err := a.reg.RevokeAdmin(r.Context(), p.IdentityID, id); err != nil {
		a.logger.Warn("Failed to demote an identity", slog.Any("error", err))
	} else {
		a.cancelIdentityAdminStreams(id)
	}
	http.Redirect(w, r, "/admin/accounts", http.StatusSeeOther)
}

// ResetIdentityPassword issues one one-time reset link for an account.
func (a *App) ResetIdentityPassword(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	identityID := chi.URLParam(r, "id")
	code, _, err := a.reg.CreatePasswordReset(r.Context(), p.IdentityID, identityID)
	if err != nil {
		a.logger.Warn("Failed to create a password reset", slog.Any("error", err))
		a.renderAdmin(w, r, pages.AdminAccounts, "could not create a reset link", "")
		return
	}
	identity, err := a.reg.GetIdentity(r.Context(), identityID)
	if err != nil {
		a.logger.Warn("Failed to name a password reset", slog.Any("error", err))
	}
	account := ""
	if identity != nil {
		account = identity.Username
		if account == "" {
			account = identity.DisplayName
		}
	}
	if account == "" {
		account = "this account"
	}
	a.renderAdminWith(w, r, pages.AdminAccounts, pages.AppView{
		NewPasswordResetLink: appOrigin(r, a.cfg.Config) + pages.ResetPath(code),
		NewPasswordResetFor:  account,
	})
}

// DisableIdentity disables one account and closes its streams in every loaded
// world.
func (a *App) DisableIdentity(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "id")
	if err := a.reg.DisableIdentity(r.Context(), p.IdentityID, id); err != nil {
		a.logger.Warn("Failed to disable an identity", slog.Any("error", err))
	}
	a.cancelIdentityStreams(id)
	http.Redirect(w, r, "/admin/accounts", http.StatusSeeOther)
}
