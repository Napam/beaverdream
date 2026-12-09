//nolint:bodyclose // bodies are closed by body() or drained as streams.
package handlers_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/lib/registry"
)

func TestSelfPasswordChangeHTTP(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "old-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if err := in.reg.GrantAdmin(ctx, in.adminID, member.ID); err != nil {
		t.Fatal(err)
	}
	one, two := in.newBrowser(t), in.newBrowser(t)
	one.login(in, "member", "old-password")
	two.login(in, "member", "old-password")
	one.play(in, "heroes")
	two.play(in, "heroes")
	_, source, _, err := in.reg.Login(ctx, "member", "old-password")
	if err != nil {
		t.Fatal(err)
	}
	_, api, err := in.reg.CreateAPIToken(ctx, member.ID, source.LoginID, source.Hash)
	if err != nil {
		t.Fatal(err)
	}
	page := body(t, one.get(in.appURLFor("/account")))
	for _, want := range []string{`action="/account/password#password"`, `autocomplete="current-password"`, `name="username" autocomplete="username" value="member"`} {
		if !strings.Contains(page, want) {
			t.Errorf("account missing %s", want)
		}
	}
	csrf := one.csrf(in, "/account")
	form := url.Values{
		"csrf":             {csrf},
		"current_password": {"old-password"},
		"new_password":     {"new-password"},
		"confirm_password": {"new-password"},
	}
	resp := one.post(in.appURLFor("/account/password"), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no csrf = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	for _, fields := range []url.Values{
		{"current_password": {"wrong"}},
		{"confirm_password": {"mismatch"}},
		{"new_password": {"short"}, "confirm_password": {"short"}},
		{"new_password": {strings.Repeat("x", 1025)}, "confirm_password": {strings.Repeat("x", 1025)}},
	} {
		attempt := make(url.Values, len(form))
		for k, v := range form {
			attempt[k] = v
		}
		for k, v := range fields {
			attempt[k] = v
		}
		resp := one.post(in.appURLFor("/account/password"), attempt)
		if resp.StatusCode != http.StatusBadRequest ||
			resp.Header.Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("invalid password response = %d, %v", resp.StatusCode, resp.Header)
		}
		if page := body(
			t,
			resp,
		); !strings.Contains(page, `role="alert"`) ||
			strings.Contains(page, `value="old-password"`) {
			t.Fatal("invalid password form has no alert or echoes password")
		}
	}
	streamDone := make([]chan struct{}, 0, 2)
	for _, b := range []*browser{one, two} {
		stream := b.get(in.playURLFor("/worlds/heroes/live"))
		if stream.StatusCode != http.StatusOK {
			t.Fatalf("live = %d", stream.StatusCode)
		}
		done := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, stream.Body); _ = stream.Body.Close(); close(done) }()
		streamDone = append(streamDone, done)
	}
	resp = one.post(in.appURLFor("/account/password"), form)
	if resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/account?password=changed#password-notice" {
		t.Fatalf("change = %d, %v, %s", resp.StatusCode, resp.Header, body(t, resp))
	}
	_ = body(t, resp)
	for _, done := range streamDone {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("play stream survived password change")
		}
	}
	page = body(t, one.get(in.appURLFor("/account?password=changed")))
	if !strings.Contains(page, `role="status"`) ||
		!strings.Contains(page, `action="/account/password#password"`) {
		t.Fatal("current browser lost its account or notice")
	}
	if strings.Contains(body(t, two.get(in.appURLFor("/account"))), `action="/account/password`) {
		t.Fatal("other browser stayed signed in")
	}
	if strings.Contains(body(t, one.get(in.playURLFor("/worlds/heroes/"))), `data-version=`) {
		t.Fatal("current browser's world survived")
	}
	if _, _, err := in.reg.Authenticate(
		ctx,
		api,
		registry.ScopeAPI,
	); !errors.Is(
		err,
		registry.ErrSessionInvalid,
	) {
		t.Fatalf("api after change = %v", err)
	}
	old := in.newBrowser(t)
	resp = old.post(
		in.appURLFor("/login"),
		url.Values{"username": {"member"}, "password": {"old-password"}},
	)
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("old password still works")
	}
	_ = body(t, resp)
	in.newBrowser(t).login(in, "member", "new-password")
	one.play(in, "heroes")
}

func TestPasswordChangeSystemAdminAndBearerRefused(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	if page := body(
		t,
		admin.get(in.appURLFor("/account")),
	); strings.Contains(page, `action="/account/password`) ||
		!strings.Contains(page, "ADMIN_PASSWORD") {
		t.Fatal("system admin has password form or no explanation")
	}
	resp := admin.post(
		in.appURLFor("/account/password"),
		url.Values{"csrf": {admin.csrf(in, "/account")}},
	)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("system admin change = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	_, token, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/account"
		if method == http.MethodPost {
			path += "/password"
		}
		req, err := http.NewRequest(method, in.appURLFor(path), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		page := body(t, resp)
		if method == http.MethodPost {
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("bearer change = %d", resp.StatusCode)
			}
		} else if strings.Contains(page, `action="/account/password`) || !strings.Contains(page, "sign in with a browser") {
			t.Fatal("bearer saw password form or no explanation")
		}
	}
}

func TestPasswordlessAccountHasNoPasswordForm(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	_, err := in.reg.CreateIdentityWithPassword(ctx, "member", "old-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	_, session, token, err := in.reg.Login(ctx, "member", "old-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.reg.DB().
		ExecContext(ctx, `UPDATE logins SET source = 'other' WHERE id = ?`, session.LoginID); err != nil {
		t.Fatal(err)
	}
	b := in.newBrowser(t)
	origin, err := url.Parse(in.appURL)
	if err != nil {
		t.Fatal(err)
	}
	b.jar.SetCookies(origin, []*http.Cookie{{Name: handlers.AppCookieName, Value: token}})
	page := body(t, b.get(in.appURLFor("/account")))
	if strings.Contains(page, `action="/account/password`) ||
		!strings.Contains(page, "this account does not use a password") {
		t.Fatal("passwordless account has a form or no explanation")
	}
	resp := b.post(in.appURLFor("/account/password"), url.Values{
		"csrf": {b.csrf(in, "/account")}, "current_password": {"old-password"},
		"new_password": {"new-password"}, "confirm_password": {"new-password"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("passwordless POST = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	if _, _, err := in.reg.Authenticate(ctx, token, registry.ScopeApp); err != nil {
		t.Fatalf("passwordless session was revoked: %v", err)
	}
}

func TestDisplayNameIsOnTheIdentityAndPostAuthorHasStableID(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 2},
	)
	id, _, _ := in.redeem(t, code, "player")
	one := in.newBrowser(t)
	one.login(in, "player", "correct horse battery")
	worldURL, _ := one.play(in, "heroes")
	two := in.newBrowser(t)
	two.login(in, "player", "correct horse battery")
	two.play(in, "heroes")

	resp := one.postWorld(worldURL, url.Values{"body": {"hello from one"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	waitFor(t, "the post", func() bool {
		return countWorldRows(t, in, in.heroesID, "turns") > 0
	})
	page := body(t, two.get(in.playURLFor("/worlds/heroes/")))
	if !strings.Contains(page, "player") ||
		!strings.Contains(page, `data-author="`+id.ID+`"`) ||
		!strings.Contains(page, `data-author-id="`+id.ID+`"`) {
		t.Errorf("the other browser does not show the identity's name and id")
	}

	// A rename is visible in the other browser on the next render. No name
	// cookie exists to go stale.
	csrf := one.csrf(in, "/account")
	resp = one.post(in.appURLFor("/account/name"), url.Values{
		"display_name": {"Renamed"}, "csrf": {csrf},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("rename: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	page = body(t, two.get(in.playURLFor("/worlds/heroes/")))
	if !strings.Contains(page, "Renamed") {
		t.Error("the other browser did not see the new display name")
	}
}

func TestLogoutEverywhereClosesEveryStream(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "player")
	one := in.newBrowser(t)
	one.login(in, "player", "correct horse battery")
	one.play(in, "heroes")
	two := in.newBrowser(t)
	two.login(in, "player", "correct horse battery")
	two.play(in, "heroes")

	streams := []*http.Response{
		one.get(in.playURLFor("/worlds/heroes/live")),
		two.get(in.playURLFor("/worlds/heroes/live")),
	}
	time.Sleep(100 * time.Millisecond)

	csrf := one.csrf(in, "/account")
	resp := one.post(in.appURLFor("/account/logout-all"), url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout all: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	for i, stream := range streams {
		done := make(chan struct{})
		go func(resp *http.Response) {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			close(done)
		}(stream)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("stream %d stayed open after log out everywhere", i)
		}
	}
	for i, b := range []*browser{one, two} {
		if strings.Contains(body(t, b.get(in.playURLFor("/worlds/heroes/"))), "data-version=") {
			t.Errorf("browser %d still plays after log out everywhere", i)
		}
	}
}

func TestAdminMintsAnAPITokenThroughTheAccountRoute(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/account")
	resp := admin.post(in.appURLFor("/account/tokens"), url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mint: status = %d", resp.StatusCode)
	}
	page := body(t, resp)
	// The token sits in the one-time flash field.
	const start = `readonly value="`
	at := strings.Index(page, start)
	if at < 0 {
		t.Fatal("the response does not show the token")
	}
	rest := page[at+len(start):]
	end := strings.Index(rest, `"`)
	token := rest[:end]
	if len(token) < 64 {
		t.Fatalf("token = %q", token)
	}
	req, _ := http.NewRequest(http.MethodGet, in.appURLFor("/admin"), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bearer: %v", err)
	}
	if page := body(t, res); !strings.Contains(page, `id="app-admin"`) {
		t.Error("the minted token does not authenticate")
	}
}

func TestAPITokenRevokeClosesItsStream(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, token, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", in.appURLFor("/admin/worlds/heroes/live?page=overview"), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, otherToken, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	otherReq, _ := http.NewRequest(
		"GET",
		in.appURLFor("/admin/worlds/heroes/live?page=overview"),
		nil,
	)
	otherReq.Header.Set("Authorization", "Bearer "+otherToken)
	other, err := http.DefaultClient.Do(otherReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Body.Close() }()
	otherDone := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, other.Body); close(otherDone) }()
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)
	revoked := b.post(
		in.appURLFor("/account/tokens/revoke"),
		url.Values{"token": {token}, "csrf": {b.csrf(in, "/account")}},
	)
	_ = revoked.Body.Close()
	if _, _, err := in.reg.Authenticate(
		context.Background(),
		token,
		registry.ScopeAPI,
	); err == nil {
		t.Fatal("token not revoked")
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }()
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		t.Error("revoked API token's admin live stream remains open")
	}
	select {
	case <-otherDone:
		t.Error("revoking one API token closed another token's stream")
	case <-time.After(100 * time.Millisecond):
	}
}
