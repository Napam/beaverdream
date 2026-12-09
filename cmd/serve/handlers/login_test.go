//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/lib/registry"
)

func TestInviteGETNeverSpendsAUse(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, err := in.reg.CreateInvite(context.Background(), in.adminID, registry.InviteParams{
		Label: "friends", MaxUses: 2,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	b := in.newBrowser(t)
	for range 10 {
		resp := b.get(in.appURLFor("/invite/" + code))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET invite: status = %d", resp.StatusCode)
		}
		_ = resp.Body.Close()
	}
	invites, err := in.reg.ListInvites(context.Background(), in.adminID)
	if err != nil {
		t.Fatalf("list invites: %v", err)
	}
	if len(invites) != 1 || invites[0].Uses != 0 {
		t.Fatalf("GET spent a use: %+v", invites)
	}
	resp := b.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"alice"}, "password": {"correct horse battery"}, "display_name": {"Alice"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("redeem: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	invites, _ = in.reg.ListInvites(context.Background(), in.adminID)
	if invites[0].Uses != 1 {
		t.Fatalf("uses = %d, want 1", invites[0].Uses)
	}
}

func TestInviteConcurrentMaxUses(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, err := in.reg.CreateInvite(context.Background(), in.adminID, registry.InviteParams{
		Label: "burst", MaxUses: 3,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			b := in.newBrowser(t)
			resp := b.post(in.appURLFor("/invite/"+code), url.Values{
				"username": {fmt.Sprintf("user%02d", i)},
				"password": {"correct horse battery"},
			})
			if resp.StatusCode == http.StatusSeeOther {
				ok.Add(1)
			}
			_ = resp.Body.Close()
		}(i)
	}
	wg.Wait()
	if got := ok.Load(); got != 3 {
		t.Fatalf("successes = %d, want exactly 3", got)
	}
	invites, _ := in.reg.ListInvites(context.Background(), in.adminID)
	if invites[0].Uses != 3 {
		t.Fatalf("uses = %d, want 3", invites[0].Uses)
	}
	identities, err := in.reg.ListIdentities(context.Background(), in.adminID)
	if err != nil {
		t.Fatalf("list identities: %v", err)
	}
	// admin plus three accounts.
	if len(identities) != 4 {
		t.Fatalf("identities = %d, want 4", len(identities))
	}
}

func TestInvalidInvitesLookTheSame(t *testing.T) {
	clock := time.Now().UTC()
	in := newInstance(t, instanceOptions{clock: func() time.Time { return clock }})
	ctx := context.Background()
	mk := func(label string, expires *time.Time) string {
		_, code, err := in.reg.CreateInvite(ctx, in.adminID, registry.InviteParams{
			Label: label, MaxUses: 1, ExpiresAt: expires,
		})
		if err != nil {
			t.Fatalf("create %s: %v", label, err)
		}
		return code
	}
	revokedCode := mk("revoked", nil)
	usedCode := mk("used", nil)
	expiredCode := mk("expired", ptr(clock.Add(-time.Minute)))
	invites, _ := in.reg.ListInvites(ctx, in.adminID)
	for _, invite := range invites {
		if invite.Label == "revoked" {
			if err := in.reg.RevokeInvite(ctx, in.adminID, invite.ID); err != nil {
				t.Fatalf("revoke: %v", err)
			}
		}
	}
	if _, _, _, err := in.reg.RedeemInvite(
		ctx,
		usedCode,
		"usedone",
		"correct horse battery",
		"",
	); err != nil {
		t.Fatalf("spend used code: %v", err)
	}
	b := in.newBrowser(t)
	statuses := map[string]int{}
	bodies := map[string]string{}
	for name, code := range map[string]string{
		"unknown": "not-a-real-code", "revoked": revokedCode,
		"used": usedCode, "expired": expiredCode,
	} {
		resp := b.post(in.appURLFor("/invite/"+code), url.Values{
			"username": {"invitee"}, "password": {"correct horse battery"},
		})
		statuses[name] = resp.StatusCode
		bodies[name] = body(t, resp)
	}
	wantStatus := statuses["unknown"]
	wantBody := bodies["unknown"]
	for name := range statuses {
		if statuses[name] != wantStatus || bodies[name] != wantBody {
			t.Errorf("%s differs: status %d body %q", name, statuses[name], bodies[name])
		}
	}
	if wantStatus != http.StatusBadRequest {
		t.Errorf("invalid invite status = %d, want 400", wantStatus)
	}
}

func ptr[T any](value T) *T { return &value }

// A bad form value must say what is wrong and cost no use, or a short password
// reads as a dead invite and the person asks for a new link.
func TestInviteFormSaysWhyItFailedAndKeepsTheUse(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, err := in.reg.CreateInvite(context.Background(), in.adminID, registry.InviteParams{
		Label: "form", MaxUses: 1,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	b := in.newBrowser(t)
	uses := func() int {
		invites, err := in.reg.ListInvites(context.Background(), in.adminID)
		if err != nil {
			t.Fatalf("list invites: %v", err)
		}
		return invites[0].Uses
	}

	short := body(t, b.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"mamma"}, "password": {"mamma"}, "display_name": {"Mamma"},
	}))
	if !strings.Contains(short, `value="mamma"`) {
		t.Fatal("the retry form dropped the typed username")
	}
	if got := uses(); got != 0 {
		t.Fatalf("a short password spent %d uses", got)
	}

	badCode := body(t, b.post(in.appURLFor("/invite/not-a-code"), url.Values{
		"username": {"mamma"}, "password": {"correct horse battery"}, "display_name": {"Mamma"},
	}))
	if short == badCode {
		t.Fatal("a short password reads exactly like a dead invite")
	}

	taken := body(t, b.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"admin"}, "password": {"correct horse battery"},
	}))
	if taken == badCode {
		t.Fatal("a taken username reads exactly like a dead invite")
	}
	if got := uses(); got != 0 {
		t.Fatalf("a taken username spent %d uses", got)
	}

	resp := b.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"mamma"}, "password": {"correct horse battery"}, "display_name": {"Mamma"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("retry: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	if got := uses(); got != 1 {
		t.Fatalf("retry left uses = %d, want 1", got)
	}
}

// next must stay on this origin. A browser turns a backslash into a slash, so
// prefix matching alone let "/\evil.com" send a fresh session off-origin.
func TestLoginNextStaysOnThisOrigin(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	cases := []struct {
		name string
		next string
		want string
	}{
		{"empty", "", "/"},
		{"root", "/", "/"},
		{"local", "/account", "/account"},
		{"local with query", "/worlds/heroes/?x=1", "/worlds/heroes/?x=1"},
		{"absolute", "https://evil.com", "/"},
		{"scheme relative", "//evil.com", "/"},
		{"backslash", `/\evil.com`, "/"},
		{"backslash only", `\evil.com`, "/"},
		{"encoded backslash", "/%5Cevil.com", "/"},
		{"triple slash", "///evil.com", "/"},
		{"tab", "/\tevil.com", "/"},
		{"crlf", "/x\r\nLocation:%20https://evil.com", "/"},
		{"javascript", "javascript:alert(1)", "/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := in.newBrowser(t)
			resp := b.post(in.appURLFor("/login"), url.Values{
				"username": {"admin"},
				"password": {acceptanceAdminPassword},
				"next":     {tc.next},
			})
			location := resp.Header.Get("Location")
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("next %q: status = %d, want 303", tc.next, resp.StatusCode)
			}
			if location != tc.want {
				t.Fatalf("next %q redirected to %q, want %q", tc.next, location, tc.want)
			}
		})
	}

	// The GET render uses the same rule, so its hidden field cannot carry a
	// value the POST would then refuse.
	page := body(t, in.newBrowser(t).get(in.appURLFor("/login?next=%2F%5Cevil.com")))
	if !strings.Contains(page, `name="next" value="/"`) {
		t.Fatal("the login form kept a hostile next value")
	}
}

func TestInvitedCredentialsWorkFromANewBrowser(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	id, _, _ := in.redeem(t, code, "alice")
	one := in.newBrowser(t)
	one.login(in, "alice", "correct horse battery")
	two := in.newBrowser(t)
	two.login(in, "alice", "correct horse battery")
	for i, b := range []*browser{one, two} {
		worldURL, _ := b.play(in, "heroes")
		if worldURL == "" {
			t.Fatalf("browser %d has no page", i)
		}
	}
	if _, err := in.reg.GetIdentity(context.Background(), id.ID); err != nil {
		t.Fatalf("identity: %v", err)
	}
}

// A browser that is already signed in cannot redeem an invite: the guard shows
// the sign-out page, the old session stays, and the code is still spendable by
// a browser with no session.
func TestRedeemingAnInviteWhileSignedInIsRefused(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	appURL, _ := url.Parse(in.appURL)
	var oldToken string
	for _, cookie := range admin.jar.Cookies(appURL) {
		if cookie.Name == handlers.AppCookieName {
			oldToken = cookie.Value
		}
	}
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	resp := admin.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"newperson"}, "password": {"correct horse battery"},
	})
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("a signed-in browser redeemed an invite")
	}
	if page := body(t, resp); !strings.Contains(page, `action="/logout"`) {
		t.Fatal("the signed-in invite POST did not get the sign-out page")
	}
	if _, _, err := in.reg.Authenticate(
		context.Background(),
		oldToken,
		registry.ScopeApp,
	); err != nil {
		t.Error("the guard revoked the existing session")
	}
	invites, _ := in.reg.ListInvites(context.Background(), in.adminID)
	if len(invites) != 1 || invites[0].Uses != 0 {
		t.Fatalf("the refused redemption spent a use: %+v", invites)
	}

	// A fresh browser has no app cookie, so the normal flow is untouched.
	fresh := in.newBrowser(t)
	resp = fresh.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"newperson"}, "password": {"correct horse battery"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("signed-out redeem: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	resp = fresh.get(in.appURLFor("/"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body(t, resp), "newperson") {
		t.Error("the redeemed browser is not signed in as the new identity")
	}
}

func TestInvalidInviteRevokesSessionWithoutCSRF(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)
	u, _ := url.Parse(in.appURL)
	var token string
	for _, c := range b.jar.Cookies(u) {
		if c.Name == handlers.AppCookieName {
			token = c.Value
		}
	}
	resp := b.post(
		in.appURLFor("/invite/not-a-code"),
		url.Values{"username": {"someone"}, "password": {"long-password"}},
	)
	_ = resp.Body.Close()
	_, _, err := in.reg.Authenticate(context.Background(), token, registry.ScopeApp)
	if err != nil {
		t.Errorf("invalid unauthenticated invite POST revoked existing app session: %v", err)
	}
}

func TestWorldPanelSignoutFormWorks(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)
	u, _ := url.Parse(in.appURL)
	var token string
	for _, c := range b.jar.Cookies(u) {
		if c.Name == handlers.AppCookieName {
			token = c.Value
		}
	}
	page := body(t, b.get(in.appURLFor("/admin/worlds/heroes/")))
	marker := `action="/logout"`
	if !strings.Contains(page, marker) {
		t.Fatal("expected rendered logout action missing")
	}
	resp := b.post(in.appURLFor("/logout"), url.Values{"csrf": {b.csrf(in, "/")}})
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 303 {
		t.Errorf("rendered sign-out form returns %d, want sign-out redirect", resp.StatusCode)
	}
	if _, _, err := in.reg.Authenticate(
		context.Background(),
		token,
		registry.ScopeApp,
	); err == nil {
		t.Error("sign-out did not revoke the app session")
	}
}

func TestInviteRetryPreservesCode(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	page := body(
		t,
		b.post(
			in.appURLFor("/invite/"+code),
			url.Values{"username": {"a"}, "password": {"long-password"}},
		),
	)
	if !strings.Contains(page, `action=""`) {
		t.Fatal("retry form does not post to the current URL")
	}
	resp := b.post(
		in.appURLFor("/invite/"+code),
		url.Values{"username": {"corrected"}, "password": {"long-password"}},
	)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("retry status = %d", resp.StatusCode)
	}
}
