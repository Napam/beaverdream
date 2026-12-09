package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
)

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
