//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/lib/registry"
)

// A handoff refused because this browser is already another visitor says so;
// the anonymous gate carries no notice.
func TestRefusedHandoffExplainsItself(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()

	_, code, _ := in.reg.CreateInvite(ctx, in.adminID, registry.InviteParams{MaxUses: 1})
	in.redeem(t, code, "intruder")
	intruder := in.newBrowser(t)
	intruder.login(in, "intruder", "correct horse battery")
	intruderCode := mintHandoffCode(t, in, intruder, "heroes")

	victim := in.newBrowser(t)
	victim.login(in, "admin", acceptanceAdminPassword)
	victim.play(in, "heroes")

	login := in.appURL + "/login"
	plain := body(t, in.newBrowser(t).get(in.playURLFor("/")))
	if !strings.Contains(plain, login) {
		t.Fatal("the anonymous gate has no login link")
	}

	resp := victim.get(in.playURLFor("/handoff?code=" + intruderCode))
	refused := body(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-identity handoff: status = %d, want 400", resp.StatusCode)
	}
	if refused == plain {
		t.Fatal("the refused handoff reads exactly like the anonymous gate")
	}
	if !strings.Contains(refused, login) {
		t.Fatal("the refused handoff lost the login link")
	}
}

func TestHandoffIsSingleUse(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	_, session, _, err := in.reg.Login(ctx, "admin", acceptanceAdminPassword)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	code, _, err := in.reg.CreateHandoff(
		ctx, in.adminID, in.adminLoginID, session.Hash, in.heroesID,
	)
	if err != nil {
		t.Fatalf("handoff: %v", err)
	}
	b := in.newBrowser(t)
	resp := b.get(in.playURLFor("/handoff?code=" + code))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first exchange: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	second := in.newBrowser(t)
	resp = second.get(in.playURLFor("/handoff?code=" + code))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("second exchange: status = %d, want 400", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

// mintHandoffCode presses enter the real way and returns the code from the
// redirect, without following it.
func mintHandoffCode(t *testing.T, in *instance, b *browser, slug string) string {
	t.Helper()
	csrf := b.csrf(in, "/")
	resp := b.post(in.appURLFor("/worlds/"+slug+"/play"), url.Values{"csrf": {csrf}})
	location := resp.Header.Get("Location")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("handoff: status = %d, want 303", resp.StatusCode)
	}
	target, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse handoff location: %v", err)
	}
	code := target.Query().Get("code")
	if code == "" {
		t.Fatalf("handoff location has no code: %q", location)
	}
	return code
}

// A live world page can fetch /handoff with a visitor's own code. With a valid
// play session for another identity already in the browser, the exchange must
// refuse, revoke the session it just minted, and leave the cookie alone.
//
// Trade-off, accepted: a person who switches app accounts and re-enters the
// same world in one browser is refused until they clear the play cookie. That
// is the cost of binding the exchange to the browser's current play identity.
func TestHandoffCannotReplaceAnExistingPlayIdentity(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()

	_, code, _ := in.reg.CreateInvite(ctx, in.adminID, registry.InviteParams{MaxUses: 1})
	intruderIdentity, _, _ := in.redeem(t, code, "intruder")
	intruderID := intruderIdentity.ID
	intruder := in.newBrowser(t)
	intruder.login(in, "intruder", "correct horse battery")
	intruderCode := mintHandoffCode(t, in, intruder, "heroes")

	victim := in.newBrowser(t)
	victim.login(in, "admin", acceptanceAdminPassword)
	victim.play(in, "heroes")
	before := sessionToken(t, victim, in.playURL, handlers.PlayCookieName)

	resp := victim.get(in.playURLFor("/handoff?code=" + intruderCode))
	page := body(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-identity handoff: status = %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(page, "go to the app") {
		t.Fatal("cross-identity handoff did not render the gate")
	}
	after := sessionToken(t, victim, in.playURL, handlers.PlayCookieName)
	if after != before {
		t.Fatal("cross-identity handoff replaced the play cookie")
	}

	// The exchange minted a play session for the intruder before it saw the
	// browser's identity, and the refusal must revoke it rather than leave a
	// usable session behind.
	var intruderPlaySessions int
	err := in.reg.DB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sessions
		WHERE identity_id = ? AND scope = 'play' AND revoked_at IS NULL`,
		intruderID,
	).Scan(&intruderPlaySessions)
	if err != nil {
		t.Fatalf("count the intruder's play sessions: %v", err)
	}
	if intruderPlaySessions != 0 {
		t.Fatalf("the refused handoff left %d active play session(s) for the intruder",
			intruderPlaySessions)
	}

	// The browser is still the admin on the play plane.
	world := body(t, victim.get(in.playURLFor("/worlds/heroes/")))
	if !strings.Contains(world, `data-name="admin"`) {
		t.Fatal("cross-identity handoff changed the play identity")
	}
}
