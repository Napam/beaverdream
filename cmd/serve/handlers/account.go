package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
)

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
