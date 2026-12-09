//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/lib/registry"
)

func TestDisablingAnIdentityClosesStreamsInEveryWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	id, _, _ := in.redeem(t, code, "player")
	player := in.newBrowser(t)
	player.login(in, "player", "correct horse battery")
	player.play(in, "heroes")

	streams := make([]*http.Response, 0, 2)
	for _, slug := range []string{"heroes", "atlas"} {
		resp := player.get(in.playURLFor("/worlds/" + slug + "/live"))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s live: status = %d", slug, resp.StatusCode)
		}
		streams = append(streams, resp)
	}
	time.Sleep(100 * time.Millisecond)

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(
		in.appURLFor("/admin/identities/"+id.ID+"/disable"),
		url.Values{"csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("disable: status = %d, body %s", resp.StatusCode, body(t, resp))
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
			t.Fatalf("stream %d did not close after disable", i)
		}
	}

	// The next play request is refused at the gate, and live asks Datastar to
	// stop retrying.
	page := player.get(in.playURLFor("/worlds/heroes/"))
	if !strings.Contains(body(t, page), "go to the app") {
		t.Error("a disabled identity still gets the page")
	}
	live := player.get(in.playURLFor("/worlds/atlas/live"))
	if live.StatusCode != http.StatusNoContent {
		t.Errorf("disabled live: status = %d, want 204", live.StatusCode)
	}
	_ = live.Body.Close()
}

// An admin can hand the role to another account, and take it back. The
// system admin account shows no destructive controls.
func TestAdminDelegatesTheAdminRole(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, err := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	member, _, _ := in.redeem(t, code, "delegate")
	if err := in.reg.SetDisplayName(context.Background(), member.ID, "Delegate Name"); err != nil {
		t.Fatalf("set delegate display name: %v", err)
	}
	memberBrowser := in.newBrowser(t)
	memberBrowser.login(in, "delegate", "correct horse battery")

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	page := body(t, admin.get(in.appURLFor("/admin/accounts")))
	if !strings.Contains(page, "system admin") {
		t.Error("accounts page does not mark the system admin")
	}
	for _, want := range []string{
		`data-username="admin"`,
		`data-username="delegate"`,
		"Delegate Name",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("accounts page is missing %q", want)
		}
	}
	if strings.Contains(page, `action="/admin/identities/`+in.adminID+`/disable"`) {
		t.Error("accounts page offers to disable the system admin")
	}
	promote := `action="/admin/identities/` + member.ID + `/promote"`
	if !strings.Contains(page, promote) {
		t.Fatalf("accounts page is missing %q", promote)
	}

	csrf := admin.csrf(in, "/admin/accounts")
	resp := admin.post(
		in.appURLFor("/admin/identities/"+member.ID+"/promote"),
		url.Values{"csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("promote: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	if ok, err := in.reg.IsAdmin(context.Background(), member.ID); err != nil || !ok {
		t.Fatalf("delegate admin = %v, %v", ok, err)
	}

	// The role is read on every request, so the existing session gains the
	// admin pages without signing in again.
	resp = memberBrowser.get(in.appURLFor("/admin"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delegate admin page: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	page = body(t, admin.get(in.appURLFor("/admin/accounts")))
	demote := `action="/admin/identities/` + member.ID + `/demote"`
	if !strings.Contains(page, demote) {
		t.Fatalf("accounts page is missing %q", demote)
	}

	memberCSRF := memberBrowser.csrf(in, "/admin/accounts")
	resp = memberBrowser.post(
		in.appURLFor("/admin/identities/"+member.ID+"/demote"),
		url.Values{"csrf": {memberCSRF}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("demote: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	if ok, err := in.reg.IsAdmin(context.Background(), member.ID); err != nil || ok {
		t.Fatalf("delegate after demote = %v, %v", ok, err)
	}
	resp = memberBrowser.get(in.appURLFor("/admin"))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("demoted account admin page: status = %d, want 404", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

// An admin issues a reset link, and the account it names must use it once.
func TestAdminIssuesOneTimePasswordReset(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, err := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	member, _, _ := in.redeem(t, code, "forgetful")
	memberBrowser := in.newBrowser(t)
	memberBrowser.login(in, "forgetful", "correct horse battery")
	memberBrowser.play(in, "heroes")
	stream := memberBrowser.get(in.playURLFor("/worlds/heroes/live"))
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("member live: status = %d", stream.StatusCode)
	}
	streamClosed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, stream.Body)
		_ = stream.Body.Close()
		close(streamClosed)
	}()

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	page := body(t, admin.get(in.appURLFor("/admin/accounts")))
	resetAction := `action="/admin/identities/` + member.ID + `/password-reset"`
	if !strings.Contains(page, resetAction) {
		t.Fatalf("accounts page is missing %q", resetAction)
	}
	if strings.Contains(page, `action="/admin/identities/`+in.adminID+`/password-reset"`) {
		t.Error("accounts page offers to reset the system admin")
	}

	resp := admin.post(
		in.appURLFor("/admin/identities/"+member.ID+"/password-reset"), nil,
	)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("reset without csrf: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	csrf := admin.csrf(in, "/admin/accounts")
	resp = admin.post(
		in.appURLFor("/admin/identities/"+member.ID+"/password-reset"),
		url.Values{"csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create reset: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	page = body(t, resp)
	if !strings.Contains(page, "password reset link · forgetful") {
		t.Error("the reset link does not name the account")
	}
	resetCode := resetCodeFromPage(t, page)

	// An admin resetting another account stays signed in.
	resp = admin.get(in.appURLFor("/admin"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin after reset: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	fresh := in.newBrowser(t)
	page = body(t, fresh.get(in.appURLFor("/reset/"+resetCode)))
	if !strings.Contains(page, "choose a new password") {
		t.Fatalf("reset page: %s", page)
	}
	resp = fresh.post(in.appURLFor("/reset/"+resetCode), url.Values{
		"password": {"new-password"}, "confirm": {"other-password"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatch: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	resp = fresh.post(in.appURLFor("/reset/"+resetCode), url.Values{
		"password": {"short"}, "confirm": {"short"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short password: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()

	resp = fresh.post(in.appURLFor("/reset/"+resetCode), url.Values{
		"password": {"new-password"}, "confirm": {"new-password"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	if got := resp.Header.Get("Location"); got != "/login?reset=1" {
		t.Errorf("reset redirect = %q", got)
	}
	_ = resp.Body.Close()
	select {
	case <-streamClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("the member's live stream stayed open after the reset")
	}

	page = body(t, memberBrowser.get(in.appURLFor("/account")))
	if strings.Contains(page, "sign out everywhere") {
		t.Error("the old app session survived the reset")
	}
	old := in.newBrowser(t)
	resp = old.post(in.appURLFor("/login"), url.Values{
		"username": {"forgetful"}, "password": {"correct horse battery"},
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("old password login: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	fresh.login(in, "forgetful", "new-password")

	resp = fresh.get(in.appURLFor("/reset/" + resetCode))
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("replayed reset: status = %d, want 400", resp.StatusCode)
	}
	_ = resp.Body.Close()
	resp = fresh.post(in.appURLFor("/reset/not-a-code"), url.Values{
		"password": {"short"}, "confirm": {"short"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown reset: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	if page := body(t, resp); strings.Contains(page, "at least 8") {
		t.Error("an unknown code reported a password error")
	}
}

func resetCodeFromPage(t *testing.T, page string) string {
	t.Helper()
	const marker = "/reset/"
	at := strings.Index(page, marker)
	if at < 0 {
		t.Fatalf("no reset link in page: %s", page)
	}
	rest := page[at+len(marker):]
	end := strings.IndexAny(rest, `"' <`)
	if end < 0 {
		t.Fatalf("unterminated reset link in page: %s", page)
	}
	if rest[:end] == "" {
		t.Fatal("empty reset code")
	}
	return rest[:end]
}

func TestInviteLinkStaysInTheListAndWorldSlugsAreUnique(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")

	resp := admin.post(in.appURLFor("/admin/invites"), url.Values{
		"label": {"one"}, "max_uses": {"1"}, "csrf": {csrf},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create invite: status = %d", resp.StatusCode)
	}
	page := body(t, resp)
	marker := in.appURL + "/invite/"
	at := strings.Index(page, marker)
	if at < 0 {
		t.Fatal("the create response does not show the invite link")
	}
	code := page[at+len(marker):]
	if end := strings.IndexAny(code, `"< `); end >= 0 {
		code = code[:end]
	}
	if len(code) < 32 {
		t.Fatalf("invite code = %q", code)
	}
	if !strings.Contains(body(t, admin.get(in.appURLFor("/admin/invites"))), marker+code) {
		t.Error("the invite list does not show the link again")
	}
	list := body(t, admin.get(in.appURLFor("/admin/invites")))
	idAt := strings.Index(list, "/admin/invites/")
	if idAt < 0 {
		t.Fatal("the invite list has no revoke form")
	}
	id := list[idAt+len("/admin/invites/"):]
	id = id[:strings.Index(id, "/")]
	revoke := admin.post(
		in.appURLFor("/admin/invites/"+id+"/revoke"),
		url.Values{"csrf": {csrf}},
	)
	_ = revoke.Body.Close()
	if !strings.Contains(body(t, admin.get(in.appURLFor("/admin/invites"))), marker+code) {
		t.Error("a revoked invite hides its link")
	}

	first := admin.post(in.appURLFor("/admin/worlds"), url.Values{"slug": {"same"}, "csrf": {csrf}})
	if first.StatusCode != http.StatusSeeOther {
		t.Fatalf("create world: status = %d", first.StatusCode)
	}
	_ = first.Body.Close()
	second := admin.post(
		in.appURLFor("/admin/worlds"),
		url.Values{"slug": {"same"}, "csrf": {csrf}},
	)
	if second.StatusCode == http.StatusSeeOther {
		t.Fatal("a duplicate slug was accepted")
	}
	_ = second.Body.Close()
	if _, err := in.reg.GetWorldBySlug(context.Background(), "same"); err != nil {
		t.Fatalf("the first world is gone: %v", err)
	}
	invalid := admin.post(
		in.appURLFor("/admin/worlds"),
		url.Values{"slug": {"../bad"}, "csrf": {csrf}},
	)
	if invalid.StatusCode == http.StatusSeeOther {
		t.Error("an invalid slug was accepted")
	}
	_ = invalid.Body.Close()
}

func TestRevokingAnInviteDoesNotDisableTheIdentity(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	invite, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	_, _, _ = in.redeem(t, code, "player")
	if err := in.reg.RevokeInvite(context.Background(), in.adminID, invite.ID); err != nil {
		t.Fatalf("revoke invite: %v", err)
	}
	b := in.newBrowser(t)
	b.login(in, "player", "correct horse battery")
	worldURL, page := b.play(in, "heroes")
	if !strings.Contains(page, "data-version=") {
		t.Fatal("revoking the invite disabled the identity")
	}
	resp := b.postWorld(worldURL, url.Values{"body": {"still allowed"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("post after invite revocation: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
}
