//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/lib/registry"
	"golang.org/x/net/html"
)

// lobbyCard is what one lobby card shows, read from its markup.
type lobbyCard struct {
	slug    string
	upvotes string
	mine    bool
	posts   string
	online  string
	// chip is the card's status chip; notice is true when it shows a status
	// message.
	chip   string
	notice bool
	// up is the vote state the card's form posts next; q, sort and created
	// are the lobby URL it returns to.
	up, q, sort, created string
}

// lobbyCards parses every world card in document order.
func lobbyCards(t *testing.T, page string) []lobbyCard {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatalf("parse lobby: %v", err)
	}
	var cards []lobbyCard
	walk(doc, func(n *html.Node) {
		id := attr(n, "id")
		if n.Data != "article" || !strings.HasPrefix(id, "world-") {
			return
		}
		card := lobbyCard{slug: strings.TrimPrefix(id, "world-"), online: "0"}
		walk(n, func(inner *html.Node) {
			switch {
			case inner.Data == "button" && attr(inner, "aria-pressed") != "":
				card.mine = attr(inner, "aria-pressed") == "true"
				card.upvotes = attr(inner, "data-upvotes")
			case attr(inner, "data-posts") != "":
				card.posts = attr(inner, "data-posts")
			case attr(inner, "data-online") != "":
				card.online = attr(inner, "data-online")
			case attr(inner, "data-chip") != "":
				card.chip = attr(inner, "data-chip")
			case attr(inner, "role") == "status":
				card.notice = true
			case inner.Data == "input" && attr(inner, "type") == "hidden":
				switch attr(inner, "name") {
				case "up":
					card.up = attr(inner, "value")
				case "q":
					card.q = attr(inner, "value")
				case "sort":
					card.sort = attr(inner, "value")
				case "created":
					card.created = attr(inner, "value")
				}
			}
		})
		cards = append(cards, card)
	})
	return cards
}

func walk(n *html.Node, visit func(*html.Node)) {
	if n.Type == html.ElementNode {
		visit(n)
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		walk(child, visit)
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func slugsOf(cards []lobbyCard) []string {
	slugs := make([]string, len(cards))
	for i, card := range cards {
		slugs[i] = card.slug
	}
	return slugs
}

func cardFor(t *testing.T, cards []lobbyCard, slug string) lobbyCard {
	t.Helper()
	for _, card := range cards {
		if card.slug == slug {
			return card
		}
	}
	t.Fatalf("no card for %s in %v", slug, slugsOf(cards))
	return lobbyCard{}
}

func (b *browser) lobby(in *instance, query string) []lobbyCard {
	b.t.Helper()
	resp := b.get(in.appURLFor("/" + query))
	if resp.StatusCode != http.StatusOK {
		b.t.Fatalf("lobby %s: status = %d", query, resp.StatusCode)
	}
	return lobbyCards(b.t, body(b.t, resp))
}

// openLive holds a play stream open on a world until the test ends, so the
// visitor counts as present.
func (b *browser) openLive(in *instance, slug string) {
	b.t.Helper()
	b.play(in, slug)
	stream := b.get(in.playURLFor("/worlds/" + slug + "/live"))
	if stream.StatusCode != http.StatusOK {
		b.t.Fatalf("live %s = %d", slug, stream.StatusCode)
	}
	b.t.Cleanup(func() { _ = stream.Body.Close() })
	go func() { _, _ = io.Copy(io.Discard, stream.Body) }()
}

// The lobby search matches slugs and creators in any case, and each sort
// orders the cards by its own count with slug breaking ties.
func TestLobbySearchAndSort(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	zoo, err := in.worlds.Create(ctx, member.ID, "zoo")
	if err != nil {
		t.Fatalf("create zoo: %v", err)
	}

	now := time.Now().UTC()
	if err := in.reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID: in.heroesID, LastTurnAt: now.Add(-time.Hour), LastStatus: "changed",
	}); err != nil {
		t.Fatal(err)
	}
	for _, stats := range []registry.WorldPostStats{
		{WorldID: in.atlasID, PostCount: 5, LastPostAt: now.Add(-2 * time.Hour)},
		{WorldID: zoo.ID, PostCount: 2, LastPostAt: now.Add(-10 * time.Minute)},
	} {
		if err := in.reg.SetWorldPostStats(ctx, stats); err != nil {
			t.Fatal(err)
		}
	}
	for _, vote := range []struct{ world, identity string }{
		{zoo.ID, in.adminID}, {in.heroesID, in.adminID}, {in.heroesID, member.ID},
	} {
		if err := in.reg.SetWorldUpvote(ctx, vote.world, vote.identity, true); err != nil {
			t.Fatal(err)
		}
	}

	b := in.newBrowser(t)
	b.login(in, "member", "member-password")
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"zoo", "heroes", "atlas"}},
		{"?sort=active", []string{"zoo", "heroes", "atlas"}},
		{"?sort=bogus", []string{"zoo", "heroes", "atlas"}},
		{"?sort=votes", []string{"heroes", "zoo", "atlas"}},
		{"?sort=new", []string{"zoo", "atlas", "heroes"}},
		{"?sort=name", []string{"atlas", "heroes", "zoo"}},
		{"?sort=posts", []string{"atlas", "zoo", "heroes"}},
		{"?sort=online", []string{"atlas", "heroes", "zoo"}},
		{"?q=ADA", []string{"zoo"}},
		{"?q=memb&sort=name", []string{"zoo"}},
		{"?q=+Her+", []string{"heroes"}},
		{"?q=zo", []string{"zoo"}},
		{"?q=nothing-here", nil},
	} {
		if got := slugsOf(b.lobby(in, tc.query)); !reflect.DeepEqual(got, tc.want) &&
			len(got)+len(tc.want) > 0 {
			t.Errorf("lobby %q = %v, want %v", tc.query, got, tc.want)
		}
	}

	page := body(t, b.get(in.appURLFor("/?q=nothing-here")))
	if !strings.Contains(page, `value="nothing-here"`) ||
		!strings.Contains(page, `action="/worlds#make-world"`) {
		t.Error("an empty search lost its query or the create form")
	}

	cards := b.lobby(in, "")
	if got := cardFor(t, cards, "atlas"); got.posts != "5" || got.online != "0" {
		t.Errorf("atlas card = %+v, want 5 posts and nobody online", got)
	}

	b.openLive(in, "heroes")
	b.openLive(in, "atlas")
	admin.openLive(in, "heroes")
	want := []string{"heroes", "atlas", "zoo"}
	waitFor(t, "the lobby to count the players", func() bool {
		return reflect.DeepEqual(slugsOf(b.lobby(in, "?sort=online")), want)
	})
	cards = b.lobby(in, "?sort=online")
	if cardFor(t, cards, "heroes").online != "2" || cardFor(t, cards, "atlas").online != "1" {
		t.Errorf("online counts = %+v, want heroes 2 and atlas 1", cards)
	}
}

func (b *browser) getDatastar(target string) *http.Response {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Accept", datastarAccept)
	req.Header.Set("Datastar-Request", "true")
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	return resp
}

// ids lists the id of every element in markup, outermost first.
func ids(t *testing.T, markup string) []string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	walk(doc, func(n *html.Node) {
		if id := attr(n, "id"); id != "" {
			found = append(found, id)
		}
	})
	return found
}

// scriptURL reads the URL a patched script puts in the address bar: its one
// quoted string.
func scriptURL(t *testing.T, markup string) string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	var path string
	walk(doc, func(n *html.Node) {
		if n.Data != "script" || n.FirstChild == nil {
			return
		}
		text := n.FirstChild.Data
		start := strings.Index(text, `"`)
		end := strings.LastIndex(text, `"`)
		if start >= 0 && end > start {
			path, _ = strconv.Unquote(text[start : end+1])
		}
	})
	return path
}

// A Datastar search patches the results without the form, so the reader's
// typing stays put, with every card's vote keeping the new search and sort.
// The address bar gets a URL that renders the same list as a plain page, and
// a plain GET still renders the whole lobby with its form.
func TestLobbyLiveSearch(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)
	plainIDs := ids(t, body(t, b.get(in.appURLFor("/"))))

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"?q=her&sort=name", []string{"heroes"}},
		{"?sort=name", []string{"atlas", "heroes"}},
		{"?q=nothing-here&sort=new", nil},
	} {
		resp := b.getDatastar(in.appURLFor("/" + tc.query))
		page := body(t, resp)
		if resp.StatusCode != http.StatusOK ||
			resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("datastar %s = %d %q", tc.query, resp.StatusCode,
				resp.Header.Get("Content-Type"))
		}
		patch := sseElements(page)
		patchedIDs := ids(t, patch)
		if len(patchedIDs) == 0 || !slices.Contains(plainIDs, patchedIDs[0]) {
			t.Errorf("datastar %s patches %v, want an element the lobby has", tc.query, patchedIDs)
		}
		if slices.Contains(patchedIDs, "lobby-q") || slices.Contains(patchedIDs, "lobby-sort") {
			t.Errorf("datastar %s patches the search form: %v", tc.query, patchedIDs)
		}
		if text, ok := lobbyStatus(t, patch); !ok || text != "" {
			t.Errorf("datastar %s status = %q (found %v), want it cleared", tc.query, text, ok)
		}

		values, err := url.ParseQuery(strings.TrimPrefix(tc.query, "?"))
		if err != nil {
			t.Fatal(err)
		}
		cards := lobbyCards(t, patch)
		if got := slugsOf(cards); !reflect.DeepEqual(got, tc.want) && len(got)+len(tc.want) > 0 {
			t.Errorf("datastar %s cards = %v, want %v", tc.query, got, tc.want)
		}
		for _, card := range cards {
			if card.q != values.Get("q") || card.sort != values.Get("sort") {
				t.Errorf("datastar %s: %s votes back to q=%q sort=%q",
					tc.query, card.slug, card.q, card.sort)
			}
		}

		path := scriptURL(t, patch)
		if !strings.HasPrefix(path, "/") {
			t.Fatalf("datastar %s sets the URL to %q", tc.query, path)
		}
		reloaded := slugsOf(b.lobby(in, strings.TrimPrefix(path, "/")))
		if !reflect.DeepEqual(reloaded, tc.want) && len(reloaded)+len(tc.want) > 0 {
			t.Errorf("reloading %s shows %v, want %v", path, reloaded, tc.want)
		}
	}

	page := body(t, b.get(in.appURLFor("/?q=her&sort=name")))
	pageIDs := ids(t, page)
	if !slices.Contains(pageIDs, "lobby-q") || !slices.Contains(pageIDs, "lobby-sort") {
		t.Errorf("plain search renders %v, want the search form", pageIDs)
	}
	cards := lobbyCards(t, page)
	if got := slugsOf(cards); !reflect.DeepEqual(got, []string{"heroes"}) ||
		cards[0].q != "her" || cards[0].sort != "name" {
		t.Errorf("plain search cards = %+v, want heroes voting back to her by name", cards)
	}
}

// An upvote posts the state the voter wants, so a repeat changes nothing. It
// needs the CSRF token, counts one vote per account, returns a plain form to
// the card in the same search, and patches only that card for Datastar.
func TestLobbyUpvote(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx,
		"member",
		"member-password",
		"Ada",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx,
		"other",
		"other-password",
		"Bo",
	); err != nil {
		t.Fatal(err)
	}
	member := in.newBrowser(t)
	member.login(in, "member", "member-password")
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	other := in.newBrowser(t)
	other.login(in, "other", "other-password")
	csrf := member.csrf(in, "/")
	upvote := in.appURLFor("/worlds/heroes/upvote")

	resp := member.post(upvote, url.Values{"up": {"1"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("upvote without csrf = %d, want 403", resp.StatusCode)
	}
	_ = body(t, resp)
	if got := cardFor(t, member.lobby(in, ""), "heroes"); got.upvotes != "0" || got.mine {
		t.Fatalf("a refused vote counted: %+v", got)
	}

	for range 2 {
		resp = member.post(upvote, url.Values{
			"csrf": {csrf}, "up": {"1"}, "q": {"her"}, "sort": {"votes"},
		})
		if resp.StatusCode != http.StatusSeeOther ||
			resp.Header.Get("Location") != "/?q=her&sort=votes#world-heroes" {
			t.Fatalf("upvote = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
		}
		_ = body(t, resp)
	}
	resp = admin.post(upvote, url.Values{"csrf": {admin.csrf(in, "/")}, "up": {"1"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/#world-heroes" {
		t.Fatalf("admin upvote = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_ = body(t, resp)

	mine := cardFor(t, member.lobby(in, "?q=her&sort=votes"), "heroes")
	if mine.upvotes != "2" || !mine.mine || mine.up != "0" || mine.q != "her" ||
		mine.sort != "votes" {
		t.Errorf(
			"member's heroes card = %+v, want 2 votes, their own, posting up=0 in the same search",
			mine,
		)
	}
	if got := cardFor(
		t,
		other.lobby(in, ""),
		"heroes",
	); got.upvotes != "2" || got.mine ||
		got.up != "1" {
		t.Errorf("other's heroes card = %+v, want 2 votes, not theirs", got)
	}
	if got := cardFor(t, other.lobby(in, ""), "atlas"); got.upvotes != "0" {
		t.Errorf("atlas got a vote meant for heroes: %+v", got)
	}

	resp = member.post(upvote, url.Values{"csrf": {csrf}, "up": {"0"}})
	_ = body(t, resp)
	if got := cardFor(t, member.lobby(in, ""), "heroes"); got.upvotes != "1" || got.mine {
		t.Errorf("after taking the vote back = %+v, want 1 vote, not theirs", got)
	}

	for _, tc := range []struct {
		target string
		up     string
		status int
	}{
		{upvote, "toggle", http.StatusBadRequest},
		{in.appURLFor("/worlds/missing/upvote"), "1", http.StatusNotFound},
	} {
		resp := member.post(tc.target, url.Values{"csrf": {csrf}, "up": {tc.up}})
		if resp.StatusCode != tc.status {
			t.Errorf("upvote %s up=%s = %d, want %d", tc.target, tc.up, resp.StatusCode, tc.status)
		}
		_ = body(t, resp)
	}

	resp = member.postDatastar(upvote, url.Values{
		"csrf": {csrf}, "up": {"1"}, "q": {"her"}, "sort": {"name"},
	})
	page := body(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("datastar upvote = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(page, "data: selector #world-heroes\n") {
		t.Fatalf("datastar upvote patches no #world-heroes: %q", page)
	}
	patched := patchedCards(t, page)
	if len(patched) != 1 {
		t.Fatalf("datastar patch carries %d cards, want 1", len(patched))
	}
	want := lobbyCard{
		slug: "heroes", upvotes: "2", mine: true, posts: "0", online: "0",
		up: "0", q: "her", sort: "name",
	}
	if patched[0] != want {
		t.Errorf("patched card = %+v, want %+v", patched[0], want)
	}
}

// patchedCards reads the cards an SSE answer patches, in order.
func patchedCards(t *testing.T, page string) []lobbyCard {
	t.Helper()
	var elements []string
	for _, line := range strings.Split(page, "\n") {
		if rest, ok := strings.CutPrefix(line, "data: elements "); ok {
			elements = append(elements, rest)
		}
	}
	return lobbyCards(t, strings.Join(elements, "\n"))
}

// In vote order a Datastar vote that changes a world's rank patches the whole
// matching grid in its new order, the order a reload would show.
func TestLobbyUpvoteReordersVoteSort(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if err := in.reg.SetWorldUpvote(ctx, in.heroesID, in.adminID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx, "member", "member-password", "Ada",
	); err != nil {
		t.Fatal(err)
	}
	member := in.newBrowser(t)
	member.login(in, "member", "member-password")
	if got := slugsOf(member.lobby(in, "?sort=votes")); !reflect.DeepEqual(
		got, []string{"heroes", "atlas"},
	) {
		t.Fatalf("vote order before = %v", got)
	}

	resp := member.postDatastar(in.appURLFor("/worlds/atlas/upvote"), url.Values{
		"csrf": {member.csrf(in, "/")}, "up": {"1"}, "sort": {"votes"},
	})
	page := body(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("datastar upvote = %d", resp.StatusCode)
	}
	want := slugsOf(member.lobby(in, "?sort=votes"))
	if !reflect.DeepEqual(want, []string{"atlas", "heroes"}) {
		t.Fatalf("vote order after = %v, want atlas first on the tie", want)
	}
	patched := patchedCards(t, page)
	if got := slugsOf(patched); !reflect.DeepEqual(got, want) {
		t.Errorf("patched cards = %v, want the reloaded order %v", got, want)
	}
	if got := cardFor(t, patched, "atlas"); got.upvotes != "1" || !got.mine {
		t.Errorf("patched atlas = %+v, want 1 vote, the member's own", got)
	}

	// The patch morphs the children of the div that holds the voted card. On
	// the page that div is the grid: its cards are every card, in order.
	if !strings.Contains(page, "data: selector div:has(> #world-atlas)\n") ||
		!strings.Contains(page, "data: mode inner\n") {
		t.Fatalf("datastar upvote does not morph the voted card's grid: %q", page)
	}
	doc, err := html.Parse(strings.NewReader(body(t, member.get(in.appURLFor("/?sort=votes")))))
	if err != nil {
		t.Fatal(err)
	}
	var grid []string
	walk(doc, func(n *html.Node) {
		if attr(n, "id") != "world-atlas" || n.Parent.Data != "div" {
			return
		}
		for child := n.Parent.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode {
				grid = append(grid, strings.TrimPrefix(attr(child, "id"), "world-"))
			}
		}
	})
	if !reflect.DeepEqual(grid, want) {
		t.Errorf("the div holding #world-atlas has %v, want the grid %v", grid, want)
	}
}

// A vote on the lobby a new world landed on keeps that world's "new" chip
// and notice, on a single patched card and across a re-sorted grid.
func TestLobbyUpvoteKeepsCreatedWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	member := in.newBrowser(t)
	member.login(in, "admin", acceptanceAdminPassword)
	csrf := member.csrf(in, "/")

	page := member.lobby(in, "?created=heroes&sort=votes")
	heroes := cardFor(t, page, "heroes")
	if heroes.chip != "new" || !heroes.notice || heroes.created != "heroes" {
		t.Errorf("created heroes card = %+v, want the new chip, notice and created", heroes)
	}
	if got := cardFor(t, page, "atlas"); got.created != "heroes" || got.chip != "" {
		t.Errorf("atlas card = %+v, want no chip and created=heroes", got)
	}

	for _, tc := range []struct{ slug, sort string }{
		{"heroes", "name"},
		{"atlas", "votes"},
	} {
		resp := member.postDatastar(in.appURLFor("/worlds/"+tc.slug+"/upvote"), url.Values{
			"csrf": {csrf}, "up": {"1"}, "sort": {tc.sort}, "created": {"heroes"},
		})
		patched := patchedCards(t, body(t, resp))
		got := cardFor(t, patched, "heroes")
		if got.chip != "new" || !got.notice || got.created != "heroes" {
			t.Errorf("vote on %s in %s order: patched heroes = %+v, want it still new",
				tc.slug, tc.sort, got)
		}
	}

	resp := member.post(in.appURLFor("/worlds/atlas/upvote"), url.Values{
		"csrf": {csrf}, "up": {"0"}, "sort": {"votes"}, "created": {"heroes"},
	})
	_ = body(t, resp)
	if got := resp.Header.Get("Location"); got != "/?created=heroes&sort=votes#world-atlas" {
		t.Errorf("plain vote returns to %q, want the same lobby", got)
	}
}

// lobbyStatus reads the lobby's status region from a page or an SSE patch:
// whether it is there and its text.
func lobbyStatus(t *testing.T, markup string) (string, bool) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	var (
		text  strings.Builder
		found bool
	)
	walk(doc, func(n *html.Node) {
		if attr(n, "id") != "lobby-status" || found {
			return
		}
		found = attr(n, "role") == "status"
		var collect func(*html.Node)
		collect = func(c *html.Node) {
			if c.Type == html.TextNode {
				text.WriteString(c.Data)
			}
			for child := c.FirstChild; child != nil; child = child.NextSibling {
				collect(child)
			}
		}
		collect(n)
	})
	return strings.TrimSpace(text.String()), found
}

func sseElements(page string) string {
	var elements []string
	for _, line := range strings.Split(page, "\n") {
		if rest, ok := strings.CutPrefix(line, "data: elements "); ok {
			elements = append(elements, rest)
		}
	}
	return strings.Join(elements, "\n")
}

// A Datastar vote that fails answers with a message in the lobby's status
// region, and a vote that works clears it. Without Datastar the failures
// keep their status codes.
func TestLobbyUpvoteFailureStatus(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	member := in.newBrowser(t)
	member.login(in, "admin", acceptanceAdminPassword)
	csrf := member.csrf(in, "/")
	if text, ok := lobbyStatus(t, body(t, member.get(in.appURLFor("/")))); !ok || text != "" {
		t.Fatalf("lobby status region = %q (found %v), want an empty status", text, ok)
	}

	upvote := in.appURLFor("/worlds/heroes/upvote")
	for _, tc := range []struct {
		name   string
		target string
		form   url.Values
		plain  int
	}{
		{"no csrf", upvote, url.Values{"up": {"1"}}, http.StatusForbidden},
		{"bad vote", upvote, url.Values{"csrf": {csrf}, "up": {"x"}}, http.StatusBadRequest},
		{
			"missing world", in.appURLFor("/worlds/missing/upvote"),
			url.Values{"csrf": {csrf}, "up": {"1"}},
			http.StatusNotFound,
		},
	} {
		resp := member.postDatastar(tc.target, tc.form)
		page := body(t, resp)
		text, ok := lobbyStatus(t, sseElements(page))
		if resp.StatusCode != http.StatusOK || !ok || text == "" {
			t.Errorf("datastar %s = %d, status %q (found %v), want a message", tc.name,
				resp.StatusCode, text, ok)
		}
		resp = member.post(tc.target, tc.form)
		_ = body(t, resp)
		if resp.StatusCode != tc.plain {
			t.Errorf("plain %s = %d, want %d", tc.name, resp.StatusCode, tc.plain)
		}
	}

	resp := member.postDatastar(upvote, url.Values{"csrf": {csrf}, "up": {"1"}})
	if text, ok := lobbyStatus(t, sseElements(body(t, resp))); !ok || text != "" {
		t.Errorf("a working vote leaves status %q (found %v), want it cleared", text, ok)
	}
}

// A Datastar vote from a session that ended says so in the lobby's status
// line, with a link to sign in. A plain vote and other writes keep the bare
// 401.
func TestLobbyUpvoteEndedSession(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	if _, err := in.reg.CreateIdentityWithPassword(
		context.Background(), "member", "member-password", "Ada",
	); err != nil {
		t.Fatal(err)
	}
	stale := in.newBrowser(t)
	stale.login(in, "member", "member-password")
	csrf := stale.csrf(in, "/")
	other := in.newBrowser(t)
	other.login(in, "member", "member-password")
	resp := other.post(
		in.appURLFor("/account/logout-all"),
		url.Values{"csrf": {other.csrf(in, "/account")}},
	)
	_ = body(t, resp)

	form := url.Values{"csrf": {csrf}, "up": {"1"}}
	resp = stale.postDatastar(in.appURLFor("/worlds/heroes/upvote"), form)
	page := body(t, resp)
	text, ok := lobbyStatus(t, sseElements(page))
	if resp.StatusCode != http.StatusOK || !ok || text == "" {
		t.Fatalf("datastar vote after the session ended = %d, status %q (found %v)",
			resp.StatusCode, text, ok)
	}
	doc, err := html.Parse(strings.NewReader(sseElements(page)))
	if err != nil {
		t.Fatal(err)
	}
	var link string
	walk(doc, func(n *html.Node) {
		if n.Data == "a" && n.Parent != nil && attr(n.Parent, "id") == "lobby-status" {
			link = attr(n, "href")
		}
	})
	if link == "" {
		t.Fatalf("the status has no sign-in link: %q", page)
	}
	if signIn := stale.get(in.appURLFor(link)); signIn.StatusCode != http.StatusOK ||
		!strings.Contains(body(t, signIn), `name="password"`) {
		t.Errorf("the status link %q does not open a sign-in form", link)
	}

	resp = stale.getDatastar(in.appURLFor("/?q=her"))
	page = body(t, resp)
	if text, ok := lobbyStatus(t, sseElements(page)); resp.StatusCode != http.StatusOK ||
		!ok || text == "" {
		t.Errorf("datastar search after the session ended = %d, status %q (found %v)",
			resp.StatusCode, text, ok)
	}

	for _, tc := range []struct {
		name string
		resp *http.Response
	}{
		{"plain vote", stale.post(in.appURLFor("/worlds/heroes/upvote"), form)},
		{"datastar create", stale.postDatastar(in.appURLFor("/worlds"), url.Values{"slug": {"x"}})},
	} {
		_ = body(t, tc.resp)
		if tc.resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s after the session ended = %d, want 401", tc.name, tc.resp.StatusCode)
		}
	}
}
