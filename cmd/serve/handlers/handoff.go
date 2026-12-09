package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
)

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
