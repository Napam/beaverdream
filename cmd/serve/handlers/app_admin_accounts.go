package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
)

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
