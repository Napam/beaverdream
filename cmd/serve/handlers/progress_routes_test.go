package handlers_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster"
)

// An admin viewer's panel links the world's admin page, through every patch.
// A player's stream never carries an admin URL.
func TestProgressPanelLinksTheAdminPageForAdminsOnly(t *testing.T) {
	h, _ := setup(t)
	want := "/admin/worlds/" + h.WorldForTest().Slug

	admin := openProgressAs(t, h, true, true)
	event := admin.next(t, []string{`id="bd-progress"`, `class="bd-pg-admin"`, want})
	if !strings.Contains(event.data, `target="_blank" rel="noopener"`) {
		t.Errorf("the admin link does not open in a new tab: %s", event.data)
	}
	h.BeginRunForTest("post", []string{"Quincy"})
	admin.next(t, []string{`id="bd-progress"`, `class="bd-pg-admin"`, want})

	player := openProgressAs(t, h, true, false)
	h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
	event = player.next(t, []string{`id="bd-progress"`})
	if strings.Contains(event.data, "/admin") || strings.Contains(event.data, "bd-pg-admin") {
		t.Errorf("a player's panel carries the admin link: %s", event.data)
	}
}

// A signed-out request gets 204 only on the two progress routes. Other play
// endpoints keep their answers even when their last segment is "progress".
func TestAnonymousProgressRoutesAnswer204OnlyOnTheirOwnPaths(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)

	for _, target := range []string{"/worlds/heroes/progress"} {
		resp := b.get(in.playURLFor(target))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("GET %s = %d, want 204", target, resp.StatusCode)
		}
	}
	for _, target := range []string{"/worlds/heroes/state/progress", "/worlds/heroes/journal/progress"} {
		resp := b.get(in.playURLFor(target))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", target, resp.StatusCode)
		}
	}
	resp := b.get(in.playURLFor("/worlds/progress/"))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNoContent {
		t.Error("a world named progress got 204 instead of the gate")
	}
}
