package pages

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// renderLobby returns the parsed page and every world card in document order.
// A view with no WorldTotal counts its own worlds, as an unsearched lobby
// does.
func renderLobby(t *testing.T, view AppView) (*html.Node, []*html.Node) {
	t.Helper()
	view.WorldTotal = max(view.WorldTotal, len(view.Worlds))
	var out bytes.Buffer
	if err := AppLobby(view).Render(context.Background(), &out); err != nil {
		t.Fatalf("render lobby: %v", err)
	}
	doc, err := html.Parse(&out)
	if err != nil {
		t.Fatalf("parse lobby: %v", err)
	}
	var cards []*html.Node
	walkHTML(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "article" && htmlAttr(n, "data-health") != "" {
			cards = append(cards, n)
		}
	})
	return doc, cards
}

func walkHTML(n *html.Node, visit func(*html.Node)) {
	visit(n)
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		walkHTML(child, visit)
	}
}

func htmlAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// findHTML returns the first element that matches, or nil.
func findHTML(n *html.Node, match func(*html.Node) bool) *html.Node {
	var found *html.Node
	walkHTML(n, func(node *html.Node) {
		if found == nil && node.Type == html.ElementNode && match(node) {
			found = node
		}
	})
	return found
}

func hasClass(n *html.Node, class string) bool {
	for _, word := range strings.Fields(htmlAttr(n, "class")) {
		if word == class {
			return true
		}
	}
	return false
}

// byAttr matches one element attribute by value.
func byAttr(key, value string) func(*html.Node) bool {
	return func(n *html.Node) bool { return htmlAttr(n, key) == value }
}

// formTo matches the form that posts to an action.
func formTo(action string) func(*html.Node) bool {
	return func(n *html.Node) bool {
		return n.Data == "form" && htmlAttr(n, "action") == action
	}
}

func hasPageSize(n *html.Node) bool { return htmlAttr(n, "data-page-size") != "" }

// The member lobby shows the same health a reader needs at a glance: a failed
// card before an alerts card, each with its own enter form, and no page-size
// bar for a member.
func TestLobbyGalleryShowsHealthInOrder(t *testing.T) {
	now := time.Now()
	view := AppView{
		Name: "Ada",
		CSRF: "csrf-1",
		Worlds: []AppWorld{
			{
				Slug:        "broken",
				HealthKnown: true,
				LastTurnAt:  now.Add(-2 * time.Hour),
				LastStatus:  "error",
				PageBytes:   200_000,
				PageLimit:   200_000,
			},
			{
				Slug:        "buzzy",
				HealthKnown: true,
				LastTurnAt:  now.Add(-5 * time.Minute),
				LastStatus:  "changed",
				Alerts:      2,
			},
		},
	}

	_, cards := renderLobby(t, view)
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	if got := htmlAttr(cards[0], "data-health"); got != "error" {
		t.Errorf("first card health = %q, want error", got)
	}
	if got := htmlAttr(cards[1], "data-health"); got != "alerts" {
		t.Errorf("second card health = %q, want alerts", got)
	}
	// The handler sorts with HealthRank before it renders, so the rank order
	// and the document order agree.
	if view.Worlds[0].HealthRank() >= view.Worlds[1].HealthRank() {
		t.Error("the error card does not rank before the alerts card")
	}

	for i, slug := range []string{"broken", "buzzy"} {
		play := "/worlds/" + slug + "/play"
		if findHTML(cards[i], formTo(play)) == nil {
			t.Errorf("%s card has no enter form for %s", slug, play)
		}
	}

	if findHTML(cards[0], byAttr("data-chip", "failed")) == nil {
		t.Error("the failed world has no failed chip")
	}
	alerts := findHTML(cards[1], byAttr("data-chip", "alerts"))
	if alerts == nil {
		t.Fatal("the world with open alerts has no alerts chip")
	}
	if got := htmlAttr(alerts, "data-alerts"); got != "2" {
		t.Errorf("alerts chip count = %q, want 2", got)
	}
	if alerts.Data != "span" {
		t.Errorf(
			"a member's alerts chip is a %s, want a plain span, not a link into admin",
			alerts.Data,
		)
	}

	for _, card := range cards {
		if findHTML(card, hasPageSize) != nil {
			t.Error("a member card carries the page-size bar")
		}
	}
}

// A card marks who is online only when someone is there, and carries its last
// active time as a machine-readable time. A world nobody played has no time.
func TestLobbyCardOnlineAndLastActive(t *testing.T) {
	active := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	_, cards := renderLobby(t, AppView{
		Name: "Ada",
		Worlds: []AppWorld{
			{Slug: "busy", Online: 2, PostCount: 9, LastActiveAt: active},
			{Slug: "quiet", PostCount: 3, LastActiveAt: active},
			{Slug: "fresh"},
		},
	})
	if len(cards) != 3 {
		t.Fatalf("cards = %d, want 3", len(cards))
	}
	hasOnline := func(n *html.Node) bool { return htmlAttr(n, "data-online") != "" }
	online := findHTML(cards[0], hasOnline)
	if online == nil || htmlAttr(online, "data-online") != "2" {
		t.Error("the busy card does not mark 2 online")
	}
	for _, card := range cards[1:] {
		if findHTML(card, hasOnline) != nil {
			t.Errorf("%s marks someone online with nobody there", htmlAttr(card, "id"))
		}
	}
	for i, want := range []string{"2026-03-04T05:06:07Z", "2026-03-04T05:06:07Z", ""} {
		stamp := findHTML(cards[i], func(n *html.Node) bool { return n.Data == "time" })
		got := ""
		if stamp != nil {
			got = htmlAttr(stamp, "datetime")
		}
		if got != want {
			t.Errorf("%s last active = %q, want %q", htmlAttr(cards[i], "id"), got, want)
		}
	}
}

// An admin's alerts chip links to the alerts card on that world's admin
// overview, where the reports themselves are listed.
func TestLobbyAlertsChipLinksForAdmins(t *testing.T) {
	view := AppView{
		Name:  "Ada",
		CSRF:  "csrf-1",
		Admin: true,
		Worlds: []AppWorld{
			{Slug: "buzzy", HealthKnown: true, LastStatus: "alert", Alerts: 2},
		},
	}
	_, cards := renderLobby(t, view)
	chip := findHTML(cards[0], byAttr("data-chip", "alerts"))
	if chip == nil {
		t.Fatal("the admin card has no alerts chip")
	}
	if chip.Data != "a" || htmlAttr(chip, "href") != "/admin/worlds/buzzy/#admin-alerts" {
		t.Errorf(
			"admin alerts chip = %s %q, want a link to the world's alerts card",
			chip.Data,
			htmlAttr(chip, "href"),
		)
	}
}

// An admin gets the page-size bar, with the percent and the bar red when the
// page is near the cap.
func TestLobbyGalleryPageBarForAdmins(t *testing.T) {
	full := AppWorld{
		Slug:        "heroes",
		HealthKnown: true,
		LastStatus:  "changed",
		PageBytes:   190_000,
		PageLimit:   200_000,
	}
	member, _ := renderLobby(t, AppView{Name: "Ada", Worlds: []AppWorld{full}})
	if findHTML(member, hasPageSize) != nil {
		t.Fatal("a member view shows the page-size bar")
	}

	_, cards := renderLobby(t, AppView{Name: "Ada", Admin: true, Worlds: []AppWorld{full}})
	if len(cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(cards))
	}
	bar := findHTML(cards[0], hasPageSize)
	if bar == nil {
		t.Fatal("an admin card has no page-size bar")
	}
	if got := htmlAttr(bar, "data-page-size"); got != itoa(full.PagePercent()) {
		t.Errorf("page size = %q, want %s", got, itoa(full.PagePercent()))
	}
	if findHTML(bar, func(n *html.Node) bool { return hasClass(n, "bg-red-500") }) == nil {
		t.Error("a nearly full page bar is not red")
	}
}

// A world the registry has no row for still renders as a card with its enter
// form: a fresh install and a deleted health row must not break the lobby.
func TestLobbyGalleryRendersWithoutHealthRows(t *testing.T) {
	_, cards := renderLobby(t, AppView{
		Name:   "Ada",
		Worlds: []AppWorld{{Slug: "fresh"}},
	})
	if len(cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(cards))
	}
	if got := htmlAttr(cards[0], "data-health"); got != "none" {
		t.Errorf("health = %q, want none", got)
	}
	if findHTML(cards[0], formTo("/worlds/fresh/play")) == nil {
		t.Error("the world with no health row has no enter form")
	}
}

// hiddenValue reads a hidden input of a form, or "" when it has none.
func hiddenValue(form *html.Node, name string) string {
	input := findHTML(form, func(n *html.Node) bool {
		return n.Data == "input" && htmlAttr(n, "name") == name
	})
	if input == nil {
		return ""
	}
	return htmlAttr(input, "value")
}

// Each card's vote form posts the state the reader wants next, with the
// search and sort it returns to, and its button reports the reader's vote.
func TestLobbyUpvoteFormPostsTheWantedState(t *testing.T) {
	_, cards := renderLobby(t, AppView{
		Name:  "Ada",
		CSRF:  "csrf-1",
		Query: "her",
		Sort:  "votes",
		Worlds: []AppWorld{
			{Slug: "heroes", Upvotes: 3, Upvoted: true},
			{Slug: "atlas"},
		},
	})
	for i, tc := range []struct {
		slug, up, pressed, count string
	}{
		{"heroes", "0", "true", "3"},
		{"atlas", "1", "false", "0"},
	} {
		form := findHTML(cards[i], formTo("/worlds/"+tc.slug+"/upvote"))
		if form == nil {
			t.Fatalf("%s card has no upvote form", tc.slug)
		}
		if htmlAttr(form, "method") != "post" {
			t.Errorf("%s upvote form method = %q, want post", tc.slug, htmlAttr(form, "method"))
		}
		for name, want := range map[string]string{
			"csrf": "csrf-1", "up": tc.up, "q": "her", "sort": "votes",
		} {
			if got := hiddenValue(form, name); got != want {
				t.Errorf("%s upvote %s = %q, want %q", tc.slug, name, got, want)
			}
		}
		button := findHTML(form, byAttr("type", "submit"))
		if button == nil {
			t.Fatalf("%s upvote form has no button", tc.slug)
		}
		if got := htmlAttr(button, "aria-pressed"); got != tc.pressed {
			t.Errorf("%s aria-pressed = %q, want %s", tc.slug, got, tc.pressed)
		}
		if got := htmlAttr(button, "data-upvotes"); got != tc.count {
			t.Errorf("%s upvotes = %q, want %s", tc.slug, got, tc.count)
		}
	}
}

// A search with no match keeps the search form filled in, renders no card,
// and offers a way back to every world. The sort select shows the order.
func TestLobbySearchWithNoMatch(t *testing.T) {
	doc, cards := renderLobby(t, AppView{
		Name:       "Ada",
		Query:      "zz",
		Sort:       "posts",
		WorldTotal: 2,
	})
	if len(cards) != 0 {
		t.Fatalf("cards = %d, want none", len(cards))
	}
	search := findHTML(doc, byAttr("role", "search"))
	if search == nil || htmlAttr(search, "method") != "get" || htmlAttr(search, "action") != "/" {
		t.Fatal("the lobby has no GET search form to /")
	}
	if got := htmlAttr(findHTML(search, byAttr("name", "q")), "value"); got != "zz" {
		t.Errorf("search value = %q, want zz", got)
	}
	selected := findHTML(search, func(n *html.Node) bool {
		return n.Data == "option" && hasAttr(n, "selected")
	})
	if selected == nil || htmlAttr(selected, "value") != "posts" {
		t.Errorf("selected sort = %v, want posts", selected)
	}
	main := findHTML(doc, func(n *html.Node) bool { return n.Data == "main" })
	if findHTML(main, byAttr("href", "/")) == nil {
		t.Error("an empty search offers no link back to every world")
	}
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

// The create form sits in a details panel above the search, so a long list
// never hides it. The panel opens by itself when a refused create comes back
// or when there is no world yet, and stays shut on a plain visit.
func TestLobbyCreatePanelSitsAboveTheList(t *testing.T) {
	worlds := []AppWorld{{Slug: "heroes"}, {Slug: "atlas"}}
	for _, tc := range []struct {
		name string
		view AppView
		open bool
	}{
		{"plain visit", AppView{Worlds: worlds}, false},
		{"refused create", AppView{Worlds: worlds, Error: "that name is taken.", NewWorldSlug: "heroes"}, true},
		{"typed name only", AppView{Worlds: worlds, NewWorldSlug: "moss"}, true},
		{"no worlds", AppView{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.view.Name, tc.view.WorldCreationKnown, tc.view.WorldCreationOpen = "Ada", true, true
			doc, _ := renderLobby(t, tc.view)
			panel := findHTML(doc, func(n *html.Node) bool { return n.Data == "details" })
			if panel == nil {
				t.Fatal("no create panel")
			}
			if hasAttr(panel, "open") != tc.open {
				t.Errorf("panel open = %v, want %v", hasAttr(panel, "open"), tc.open)
			}
			if first := panel.FirstChild; first == nil || first.Data != "summary" {
				t.Error("the panel does not start with its summary")
			}
			form := findHTML(panel, formTo("/worlds#make-world"))
			if form == nil || findHTML(panel, byAttr("id", "make-world")) == nil {
				t.Fatal("the panel has no create form at #make-world")
			}
			if got := htmlAttr(
				findHTML(form, byAttr("name", "slug")),
				"value",
			); got != tc.view.NewWorldSlug {
				t.Errorf("slug value = %q, want %q", got, tc.view.NewWorldSlug)
			}
			if tc.view.Error != "" && findHTML(form, byAttr("role", "alert")) == nil {
				t.Error("the refused create shows no error in the panel")
			}
			if len(tc.view.Worlds) > 0 &&
				!before(doc, panel, findHTML(doc, byAttr("role", "search"))) {
				t.Error("the create panel comes after the search")
			}
		})
	}
}

// A member without creation rights gets no button and no form; an admin keeps
// both while creation is closed to members.
func TestLobbyCreatePanelFollowsThePolicy(t *testing.T) {
	worlds := []AppWorld{{Slug: "heroes"}}
	for _, tc := range []struct {
		name  string
		view  AppView
		panel bool
	}{
		{"member, open", AppView{WorldCreationKnown: true, WorldCreationOpen: true}, true},
		{"member, closed", AppView{WorldCreationKnown: true}, false},
		{"admin, closed", AppView{WorldCreationKnown: true, Admin: true}, true},
		{"unknown policy", AppView{Admin: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.view.Name, tc.view.Worlds = "Ada", worlds
			doc, _ := renderLobby(t, tc.view)
			hasPanel := findHTML(doc, func(n *html.Node) bool { return n.Data == "summary" }) != nil
			hasForm := findHTML(doc, formTo("/worlds#make-world")) != nil
			if hasPanel != tc.panel || hasForm != tc.panel {
				t.Errorf("panel = %v, form = %v, want %v", hasPanel, hasForm, tc.panel)
			}
		})
	}
}

// A refused create from a member without rights still shows its error near
// the top, before the search.
func TestLobbyRefusedCreateWithoutRightsShowsAtTheTop(t *testing.T) {
	doc, _ := renderLobby(t, AppView{
		Name:               "Ada",
		Worlds:             []AppWorld{{Slug: "heroes"}},
		WorldCreationKnown: true,
		Error:              "making worlds is closed.",
	})
	alert := findHTML(doc, byAttr("id", "make-world"))
	if alert == nil || htmlAttr(alert, "role") != "alert" {
		t.Fatal("no alert at #make-world")
	}
	if !before(doc, alert, findHTML(doc, byAttr("role", "search"))) {
		t.Error("the error comes after the search")
	}
}

// before reports whether a comes before b in document order.
func before(doc, a, b *html.Node) bool {
	var seen []*html.Node
	walkHTML(doc, func(n *html.Node) {
		if n == a || n == b {
			seen = append(seen, n)
		}
	})
	return len(seen) == 2 && seen[0] == a
}
