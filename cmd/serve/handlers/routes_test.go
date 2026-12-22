//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/registry"
)

func TestRoutesStayOnTheirPlane(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	resp := admin.get(in.appURLFor("/worlds/heroes/live"))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("app serves a play route: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// The play plane answers app paths with its gate, never a login form.
	resp = b.get(in.playURLFor("/admin"))
	if page := body(t, resp); strings.Contains(page, `name="password"`) ||
		strings.Contains(page, `id="admin-body"`) {
		t.Error("play plane served an admin page")
	}
	resp = b.get(in.playURLFor("/login"))
	if page := body(t, resp); strings.Contains(page, `name="password"`) {
		t.Error("play plane served the app login form")
	}
}

func TestNonAdminCannotManageWorldsOrInvites(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "member")
	b := in.newBrowser(t)
	b.login(in, "member", "correct horse battery")
	csrf := b.csrf(in, "/")

	for _, target := range []string{"/admin/worlds", "/admin/invites"} {
		resp := b.post(in.appURLFor(target), url.Values{
			"csrf": {csrf}, "slug": {"nope"}, "label": {"x"}, "max_uses": {"1"},
		})
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", target, resp.StatusCode)
		}
		_ = resp.Body.Close()
	}
}

func TestWorldAdminRoutesArePrefixedAndWorking(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	resp := admin.get(in.appURLFor("/admin/worlds/heroes/"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("world admin: status = %d", resp.StatusCode)
	}
	page := body(t, resp)
	for _, want := range []string{
		`id="admin-body"`,
		`/admin/worlds/heroes/changesets`,
		`/admin/worlds/heroes/site`,
		`/admin/worlds/heroes/journal`,
		in.playURL + "/worlds/heroes/",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("world admin page is missing %q", want)
		}
	}
	if strings.Contains(page, `href="/admin/changesets"`) {
		t.Error("world admin page links to the root admin")
	}

	// The renamed routes answer through the router, not only as handlers.
	csrf := admin.csrf(in, "/admin/worlds/heroes/")
	resp = admin.post(in.appURLFor("/admin/worlds/heroes/changeset"), url.Values{
		"csrf":        {csrf},
		"instruction": {"mocknoop keep it"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("send instruction: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	handle := in.worldDB(t, in.heroesID)
	// The instruction is queued and runs after the response.
	var turnID int64
	waitFor(t, "the instruction turn", func() bool {
		if err := handle.DB.QueryRowContext(
			context.Background(),
			`SELECT COALESCE(MAX(id), 0) FROM turns WHERE kind = 'changeset'`,
		).Scan(&turnID); err != nil {
			t.Fatalf("newest changeset: %v", err)
		}
		return turnID != 0
	})

	resp = admin.get(in.appURLFor("/admin/worlds/heroes/changesets"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("changeset list: status = %d", resp.StatusCode)
	}
	if list := body(t, resp); !strings.Contains(list, `id="admin-body"`) {
		t.Error("changeset list did not render the admin panel")
	}

	resp = admin.get(in.appURLFor(fmt.Sprintf("/admin/worlds/heroes/changesets/%d", turnID)))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("changeset detail: status = %d", resp.StatusCode)
	}
	if detail := body(t, resp); !strings.Contains(detail, `id="admin-body"`) {
		t.Error("changeset detail did not render the admin panel")
	}

	resp = admin.get(in.appURLFor("/admin/worlds/heroes/turns"))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("retired turns route: status = %d, want 404", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// A member cannot reach another world's admin.
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "member")
	member := in.newBrowser(t)
	member.login(in, "member", "correct horse battery")
	resp = member.get(in.appURLFor("/admin/worlds/heroes/"))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("member world admin: status = %d, want 404", resp.StatusCode)
	}
	_ = resp.Body.Close()
}
