//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/lib/webmaster/skills"
)

// The instance admin is split into sections, and the world pages name their
// world and offer a way back and across.
func TestAppAdminSectionsAndWorldSwitcher(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	resp := admin.get(in.appURLFor("/admin"))
	page := body(t, resp)
	for _, want := range []string{
		`id="app-admin"`,
		`href="/admin/invites"`,
		`href="/admin/accounts"`,
		`href="/admin/worlds/heroes/"`,
		`action="/admin/worlds"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("worlds page is missing %q", want)
		}
	}

	resp = admin.get(in.appURLFor("/admin/invites"))
	page = body(t, resp)
	if !strings.Contains(page, `action="/admin/invites"`) {
		t.Error("invites page is missing its create form")
	}
	if !strings.Contains(page, `aria-current="page"`) {
		t.Error("invites page does not mark the active tab")
	}
	if strings.Contains(page, "new world slug") {
		t.Error("invites page shows the world form")
	}

	resp = admin.get(in.appURLFor("/admin/accounts"))
	page = body(t, resp)
	if !strings.Contains(page, "cannot be reset, demoted or disabled") {
		t.Error("accounts page is missing the system admin protection note")
	}
	if strings.Contains(page, `action="/admin/invites"`) {
		t.Error("accounts page shows the invite form")
	}

	// A second world turns the breadcrumb into a switcher.
	if _, err := in.worlds.Create(context.Background(), in.adminID, "second"); err != nil {
		t.Fatalf("create second world: %v", err)
	}
	resp = admin.get(in.appURLFor("/admin/worlds/heroes/"))
	page = body(t, resp)
	for _, want := range []string{
		`href="/admin"`,
		`id="admin-world-switcher"`,
		`value="/admin/worlds/heroes/"`,
		`value="/admin/worlds/second/"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("world admin page is missing %q", want)
		}
	}
}

func TestAdminModelListsEverySkillAndTool(t *testing.T) {
	in := newInstance(t, instanceOptions{modelName: "distinctive-model-xyz"})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	page := body(t, admin.get(in.appURLFor("/admin/model")))
	if !strings.Contains(page, `data-model-name="distinctive-model-xyz"`) ||
		!strings.Contains(page, "distinctive-model-xyz") {
		t.Error("model page does not show the configured model name")
	}
	for _, skill := range skills.All {
		if !strings.Contains(page, `data-skill="`+skill.Name+`"`) {
			t.Errorf("model page is missing skill %q", skill.Name)
		}
	}
	registered := webmaster.Tools()
	if len(registered) == 0 {
		t.Fatal("no tools are registered")
	}
	for _, tool := range registered {
		if !strings.Contains(page, `data-tool="`+tool.Name+`"`) {
			t.Errorf("model page is missing tool %q", tool.Name)
		}
	}
	if !strings.Contains(page, `href="/admin/model"`) ||
		!strings.Contains(page, `aria-current="page"`) {
		t.Error("model page does not mark its tab")
	}

	anon := in.newBrowser(t)
	refused := body(t, anon.get(in.appURLFor("/admin/model")))
	if strings.Contains(refused, `data-skill=`) {
		t.Error("an anonymous request read the model page")
	}
}

func TestUserPagesShowTheBackOfficeDoorwayOnlyToAdmins(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	page := body(t, admin.get(in.appURLFor("/")))
	if !strings.Contains(page, `href="/admin"`) {
		t.Error("the lobby has no way into the back office for an admin")
	}
	if strings.Contains(page, `aria-current="page"`) {
		t.Error("the user lobby marks a tab as current")
	}
	if !strings.Contains(page, `href="/admin/worlds/heroes/"`) {
		t.Error("the admin's lobby row has no manage link")
	}

	_, code, err := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	player := in.newBrowser(t)
	resp := player.post(in.appURLFor("/invite/"+code), url.Values{
		"username": {"player"}, "password": {"correct horse battery"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("redeem: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	page = body(t, player.get(in.appURLFor("/")))
	if strings.Contains(page, `href="/admin`) {
		t.Error("a non-admin lobby shows the back office")
	}
	if strings.Contains(page, ">manage<") {
		t.Error("a non-admin lobby shows a manage button")
	}
}
