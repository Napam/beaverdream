//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/lib/registry"
)

func TestAppGateScopesAndFrameHeaders(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)

	login := b.get(in.appURLFor("/admin"))
	if login.StatusCode != http.StatusOK || strings.Contains(body(t, login), `id="admin-body"`) {
		t.Fatal("anonymous admin request is not the login page")
	}

	page := b.get(in.playURLFor("/worlds/heroes/"))
	if page.StatusCode != http.StatusOK || strings.Contains(body(t, page), "data-version=") {
		t.Fatal("anonymous request did not get the gate page")
	}
	live := b.get(in.playURLFor("/worlds/heroes/live"))
	if live.StatusCode != http.StatusNoContent {
		t.Fatalf("anonymous live: status = %d, want 204", live.StatusCode)
	}
	_ = live.Body.Close()

	for _, target := range []string{"/login", "/admin", "/invite/nope", "/does-not-exist"} {
		resp := b.get(in.appURLFor(target))
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q, want DENY", target, got)
		}
		if got := resp.Header.Get("Cross-Origin-Opener-Policy"); got != "same-origin" {
			t.Errorf("%s: Cross-Origin-Opener-Policy = %q, want same-origin", target, got)
		}
		_ = resp.Body.Close()
	}
	if got := page.Header.Get("Cross-Origin-Opener-Policy"); got != "" {
		t.Errorf("the play plane has Cross-Origin-Opener-Policy = %q, want none", got)
	}
}

// A world may be named after a machine endpoint. Its page is still a page, so
// an anonymous visit gets the gate, while the endpoint path on any world is
// refused as JSON.
func TestMachinePathsReadTheSegmentAfterTheSlug(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	slugs := []string{"state", "statecraft", "budget", "errors", "journal"}
	for _, slug := range slugs {
		if _, err := in.worlds.Create(context.Background(), in.adminID, slug); err != nil {
			t.Fatalf("create %s: %v", slug, err)
		}
	}

	anonymous := in.newBrowser(t)
	for _, slug := range slugs {
		resp := anonymous.get(in.playURLFor("/worlds/" + slug + "/"))
		page := body(t, resp)
		if resp.StatusCode != http.StatusOK || strings.Contains(page, "data-version=") {
			t.Errorf("%s page: status = %d, want the gate", slug, resp.StatusCode)
		}
	}

	for _, target := range []string{
		"/worlds/heroes/state",
		"/worlds/heroes/journal/moves",
		"/worlds/heroes/budget",
		"/worlds/heroes/version",
	} {
		resp := anonymous.get(in.playURLFor(target))
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", target, resp.StatusCode)
		}
		_ = resp.Body.Close()
	}
	resp := anonymous.post(in.playURLFor("/worlds/heroes/errors"), nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous errors post: status = %d, want 401", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestCSRFOnCookieAppWrites(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	missing := admin.post(in.appURLFor("/admin/worlds"), url.Values{"slug": {"neworld"}})
	if missing.StatusCode != http.StatusForbidden {
		t.Fatalf("world create without csrf: status = %d, want 403", missing.StatusCode)
	}
	_ = missing.Body.Close()

	csrf := admin.csrf(in, "/")
	ok := admin.post(in.appURLFor("/admin/worlds"), url.Values{"slug": {"neworld"}, "csrf": {csrf}})
	if ok.StatusCode != http.StatusSeeOther {
		t.Fatalf("world create with csrf: status = %d, body %s", ok.StatusCode, body(t, ok))
	}
	_ = ok.Body.Close()

	// The handoff is an app write too.
	missing = admin.post(in.appURLFor("/worlds/heroes/play"), nil)
	if missing.StatusCode != http.StatusForbidden {
		t.Fatalf("handoff without csrf: status = %d, want 403", missing.StatusCode)
	}
	_ = missing.Body.Close()
}

func TestBearerOnlyAndScopeSeparation(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, token, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatalf("mint api token: %v", err)
	}
	do := func(method, target, bearer string) *http.Response {
		req, _ := http.NewRequest(method, target, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		return resp
	}

	resp := do(http.MethodGet, in.appURLFor("/admin"), token)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body(t, resp), `id="app-admin"`) {
		t.Fatalf("bearer admin: status = %d", resp.StatusCode)
	}
	resp = do(http.MethodGet, in.playURLFor("/worlds/heroes/live"), token)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bearer on play live: status = %d, want 204", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// A bearer request is not ambient, so it skips CSRF.
	req, _ := http.NewRequest(http.MethodPost, in.appURLFor("/admin/worlds"),
		strings.NewReader("slug=bearerworld"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bearer world create: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bearer world create: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if _, err := in.reg.GetWorldBySlug(context.Background(), "bearerworld"); err != nil {
		t.Fatalf("bearer world create did not create the world: %v", err)
	}

	// A query or form token is not a credential.
	resp = do(http.MethodGet, in.appURLFor("/admin?token="+token), "")
	if strings.Contains(body(t, resp), `id="app-admin"`) {
		t.Fatal("a query token opened the admin panel")
	}
	req, _ = http.NewRequest(http.MethodGet, in.appURLFor("/admin"), nil)
	req.Header.Set("X-Admin-Token", token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("legacy header: %v", err)
	}
	if strings.Contains(body(t, resp), `id="app-admin"`) {
		t.Fatal("X-Admin-Token opened the admin panel")
	}

	if err := in.reg.RevokeAPIToken(context.Background(), token); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	resp = do(http.MethodGet, in.appURLFor("/admin"), token)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked bearer: status = %d, want 401", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestCookieContractAndScopeSeparation(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	loginResp := admin.post(in.appURLFor("/login"), url.Values{
		"username": {"admin"}, "password": {acceptanceAdminPassword}, "next": {"/"},
	})
	if loginResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: status = %d", loginResp.StatusCode)
	}
	appSetCookie := loginResp.Header.Get("Set-Cookie")
	_ = loginResp.Body.Close()
	if !strings.Contains(appSetCookie, handlers.AppCookieName+"=") ||
		!strings.Contains(appSetCookie, "HttpOnly") ||
		!strings.Contains(appSetCookie, "SameSite=Lax") ||
		strings.Contains(appSetCookie, "Domain=") ||
		!strings.Contains(appSetCookie, "Expires=") {
		t.Fatalf("app Set-Cookie = %q", appSetCookie)
	}

	appURL, _ := url.Parse(in.appURL)
	playURL, _ := url.Parse(in.playURL)
	var appCookie, playCookie *http.Cookie
	for _, cookie := range admin.jar.Cookies(appURL) {
		if cookie.Name == handlers.AppCookieName {
			appCookie = cookie
		}
	}
	if appCookie == nil {
		t.Fatal("login set no app cookie")
	}
	_, appSession, err := in.reg.Authenticate(
		context.Background(),
		appCookie.Value,
		registry.ScopeApp,
	)
	if err != nil {
		t.Fatalf("app session: %v", err)
	}
	if appSession.ExpiresAt == nil || time.Until(*appSession.ExpiresAt) < 6*24*time.Hour {
		t.Errorf("app session expiry = %v, want about 7 days", appSession.ExpiresAt)
	}

	// Press enter manually, so the handoff's Set-Cookie is visible.
	csrf := admin.csrf(in, "/")
	playResp := admin.post(in.appURLFor("/worlds/heroes/play"), url.Values{"csrf": {csrf}})
	target := playResp.Header.Get("Location")
	_ = playResp.Body.Close()
	handoff := admin.get(target)
	playSetCookie := handoff.Header.Get("Set-Cookie")
	_ = handoff.Body.Close()
	if !strings.Contains(playSetCookie, handlers.PlayCookieName+"=") ||
		!strings.Contains(playSetCookie, "HttpOnly") ||
		!strings.Contains(playSetCookie, "SameSite=Lax") ||
		strings.Contains(playSetCookie, "Domain=") ||
		strings.Contains(playSetCookie, "Expires=") {
		t.Fatalf("play Set-Cookie = %q", playSetCookie)
	}
	for _, cookie := range admin.jar.Cookies(playURL) {
		if cookie.Name == handlers.PlayCookieName {
			playCookie = cookie
		}
	}
	if playCookie == nil {
		t.Fatal("handoff set no play cookie")
	}
	_, playSession, err := in.reg.Authenticate(
		context.Background(),
		playCookie.Value,
		registry.ScopePlay,
	)
	if err != nil {
		t.Fatalf("play session: %v", err)
	}
	if playSession.ExpiresAt != nil {
		t.Errorf("play session expiry = %v, want none", playSession.ExpiresAt)
	}

	// Each cookie is refused on the other plane even though the browser may
	// send both to both ports.
	appOnly := in.newBrowser(t)
	appOnly.jar.SetCookies(
		playURL,
		[]*http.Cookie{{Name: handlers.AppCookieName, Value: appCookie.Value}},
	)
	resp := appOnly.get(in.playURLFor("/worlds/heroes/"))
	if strings.Contains(body(t, resp), "data-version=") {
		t.Error("the app cookie opened a world")
	}

	playOnly := in.newBrowser(t)
	playOnly.jar.SetCookies(
		appURL,
		[]*http.Cookie{{Name: handlers.PlayCookieName, Value: playCookie.Value}},
	)
	resp = playOnly.get(in.appURLFor("/account"))
	if strings.Contains(body(t, resp), "sign out everywhere") {
		t.Error("the play cookie opened the account page")
	}
}

func TestSystemAdminRotationRevokesEverySession(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	admin.play(in, "heroes")
	_, token, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatalf("api token: %v", err)
	}

	if _, err := in.reg.EnsureSystemAdmin(context.Background(), "a new password"); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if _, _, err := in.reg.Authenticate(
		context.Background(),
		token,
		registry.ScopeAPI,
	); err == nil {
		t.Error("the old api token survived rotation")
	}
	resp := admin.get(in.appURLFor("/account"))
	if strings.Contains(body(t, resp), "sign out everywhere") {
		t.Error("the old app session survived rotation")
	}
	resp = admin.get(in.playURLFor("/worlds/heroes/"))
	if strings.Contains(body(t, resp), "data-version=") {
		t.Error("the old play session survived rotation")
	}
	fresh := in.newBrowser(t)
	fresh.login(in, "admin", "a new password")
}

func TestRevokingOneSessionLeavesTheOtherPlaneAlone(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "player")
	b := in.newBrowser(t)
	b.login(in, "player", "correct horse battery")
	b.play(in, "heroes")
	appURL, _ := url.Parse(in.appURL)
	var appToken string
	for _, cookie := range b.jar.Cookies(appURL) {
		if cookie.Name == handlers.AppCookieName {
			appToken = cookie.Value
		}
	}
	if err := in.reg.RevokeSession(context.Background(), appToken); err != nil {
		t.Fatalf("revoke app session: %v", err)
	}
	resp := b.get(in.appURLFor("/account"))
	if strings.Contains(body(t, resp), "sign out everywhere") {
		t.Error("the revoked app session still works")
	}
	page := b.get(in.playURLFor("/worlds/heroes/"))
	if !strings.Contains(body(t, page), "data-version=") {
		t.Error("revoking the app session closed the play session")
	}
}

// sessionToken reads one named cookie out of a browser jar.
func sessionToken(t *testing.T, b *browser, rawURL, name string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse %s: %v", rawURL, err)
	}
	for _, cookie := range b.jar.Cookies(u) {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	t.Fatalf("%s is not in the jar", name)
	return ""
}

// A deeper-path cookie shadow sends two cookies of one name, and the browser
// orders the longer path first. Request.Cookie would return the attacker's, so
// every duplicate must fail closed instead. That turns the shadow into a
// refused request: a duplicate at a deeper path is a denial of service, which
// is acceptable, and picking either cookie would be an identity hijack.
func TestDuplicatePlayCookieIsRefused(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	admin.play(in, "heroes")
	adminToken := sessionToken(t, admin, in.playURL, handlers.PlayCookieName)

	_, code, _ := in.reg.CreateInvite(ctx, in.adminID, registry.InviteParams{MaxUses: 1})
	in.redeem(t, code, "intruder")
	intruder := in.newBrowser(t)
	intruder.login(in, "intruder", "correct horse battery")
	intruder.play(in, "heroes")
	intruderToken := sessionToken(t, intruder, in.playURL, handlers.PlayCookieName)

	req, err := http.NewRequest(http.MethodGet, in.playURLFor("/worlds/heroes/"), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	// Attacker's deeper-path cookie first, the admin's Path=/ cookie second.
	req.Header.Set("Cookie",
		handlers.PlayCookieName+"="+intruderToken+"; "+
			handlers.PlayCookieName+"="+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("duplicate play cookie request: %v", err)
	}
	page := body(t, resp)

	if strings.Contains(page, `data-name="intruder"`) {
		t.Fatal("a duplicate play cookie resolved the request to the attacker identity")
	}
	if strings.Contains(page, `data-version="`) {
		t.Fatal("a duplicate play cookie authenticated a play session")
	}
	if !strings.Contains(page, "go to the app") {
		t.Fatalf("a duplicate play cookie did not get the gate page")
	}
}

// The same shadow on the app plane: the attacker's non-admin cookie must not
// be picked, so the request is anonymous instead of resolving to the attacker
// (which used to downgrade the admin panel to a 404).
func TestDuplicateAppCookieIsRefused(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	adminToken := sessionToken(t, admin, in.appURL, handlers.AppCookieName)

	_, code, _ := in.reg.CreateInvite(ctx, in.adminID, registry.InviteParams{MaxUses: 1})
	_, _, intruderToken := in.redeem(t, code, "intruder")

	req, err := http.NewRequest(http.MethodGet, in.appURLFor("/admin"), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Cookie",
		handlers.AppCookieName+"="+intruderToken+"; "+
			handlers.AppCookieName+"="+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("duplicate app cookie request: %v", err)
	}
	page := body(t, resp)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("duplicate app cookie: status = %d, want the login page", resp.StatusCode)
	}
	if strings.Contains(page, `id="app-admin"`) || strings.Contains(page, `id="admin-body"`) {
		t.Fatal("a duplicate app cookie authenticated an app session")
	}
	if !strings.Contains(page, `name="password"`) {
		t.Fatal("a duplicate app cookie did not get the login page")
	}
}
