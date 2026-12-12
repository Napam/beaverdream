package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
	"github.com/starfederation/datastar-go/datastar"
)

// Lobby lists the ready worlds that match the search q, in the order sort
// names. A Datastar search gets only the results patched and the address bar
// replaced with the search's URL, so a reload shows the same list.
func (a *App) Lobby(w http.ResponseWriter, r *http.Request) {
	if !isDatastar(r) {
		a.renderLobby(w, r, "")
		return
	}
	view, err := a.lobbyView(r)
	if err != nil {
		a.logger.Error("Failed to list worlds", slog.Any("error", err))
		a.lobbyStatus(w, r, "the worlds did not load. try again.")
		return
	}
	var b strings.Builder
	if err := pages.LobbyResults(view).Render(r.Context(), &b); err != nil {
		a.logger.Error("Failed to render the lobby results", slog.Any("error", err))
		a.lobbyStatus(w, r, "the worlds did not load. try again.")
		return
	}
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElements(b.String()); err != nil {
		a.logger.Error("Failed to patch the lobby results", slog.Any("error", err))
		return
	}
	path := lobbyPath(view.Query, view.Sort, view.CreatedSlug)
	replace := "history.replaceState(null, '', " + strconv.Quote(path) + ")"
	if err := sse.ExecuteScript(replace); err != nil {
		a.logger.Error("Failed to replace the lobby URL", slog.Any("error", err))
	}
}

func (a *App) renderLobby(w http.ResponseWriter, r *http.Request, message string) {
	view, err := a.lobbyView(r)
	if err != nil {
		a.logger.Error("Failed to list worlds", slog.Any("error", err))
		http.Error(w, "Could not load the worlds", http.StatusInternalServerError)
		return
	}
	view.Error = message
	view.NewWorldSlug = r.PostFormValue("slug")
	if message != "" {
		view.CreatedSlug = ""
	}
	view.WorldCreationOpen, err = a.reg.WorldCreationOpen(r.Context())
	view.WorldCreationKnown = err == nil
	if err != nil {
		a.logger.Error("Failed to read world creation", slog.Any("error", err))
	}
	a.renderApp(w, r, pages.AppLobby(view))
}

// lobbyView is the reader and the lobby URL's search, sort and created world,
// with the cards that match in their order.
func (a *App) lobbyView(r *http.Request) (pages.AppView, error) {
	rows, err := a.reg.ListReadyWorlds(r.Context())
	if err != nil {
		return pages.AppView{}, err
	}
	worlds := a.lobbyWorlds(r, rows)
	p := principalFrom(r)
	query := r.URL.Query()
	view := pages.AppView{
		Name:        p.DisplayName,
		Admin:       p.Admin,
		CSRF:        p.CSRFToken,
		Query:       strings.TrimSpace(query.Get("q")),
		Sort:        lobbySort(query.Get("sort")),
		CreatedSlug: query.Get("created"),
		WorldTotal:  len(worlds),
	}
	view.Worlds = searchLobby(worlds, view.Query)
	sortLobby(view.Worlds, view.Sort)
	return view, nil
}

// lobbyWorlds reads what the lobby cards of the ready worlds rows show. A
// failed read of the votes, posts or creators is logged and leaves those
// counts empty, so the lobby still renders.
func (a *App) lobbyWorlds(r *http.Request, rows []registry.World) []pages.AppWorld {
	ctx := r.Context()
	worlds := make([]pages.AppWorld, 0, len(rows))
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		worlds = append(worlds, appWorld(row, r, a.cfg.Config))
		ids = append(ids, row.ID)
	}
	worlds = a.attachWorldHealth(ctx, worlds)

	upvotes, err := a.reg.GetWorldUpvotes(ctx, ids, principalFrom(r).IdentityID)
	if err != nil {
		a.logger.Error("Failed to read world upvotes", slog.Any("error", err))
	}
	stats, err := a.reg.GetWorldPostStats(ctx, ids)
	if err != nil {
		a.logger.Error("Failed to read world post stats", slog.Any("error", err))
	}
	creators, err := a.reg.GetWorldCreators(ctx, ids)
	if err != nil {
		a.logger.Error("Failed to read world creators", slog.Any("error", err))
	}
	online := a.lobbyOnline(rows)
	for i := range worlds {
		world := &worlds[i]
		world.Upvotes = upvotes[world.ID].Count
		world.Upvoted = upvotes[world.ID].Mine
		world.PostCount = stats[world.ID].PostCount
		world.LastActiveAt = world.LastTurnAt
		if last := stats[world.ID].LastPostAt; last.After(world.LastActiveAt) {
			world.LastActiveAt = last
		}
		world.CreatorName = creators[world.ID].DisplayName
		world.CreatorUsername = creators[world.ID].Username
		world.Online = online[world.ID]
	}
	return worlds
}

// lobbyOnline counts the visitors on the page of each world in rows. A world
// that is not loaded has nobody on it.
func (a *App) lobbyOnline(rows []registry.World) map[string]int {
	a.mu.Lock()
	runtimes := make(map[string]*worldRuntime, len(rows))
	for _, row := range rows {
		if rt := a.runtimes[row.ID]; rt != nil && !rt.closing {
			runtimes[row.ID] = rt
		}
	}
	a.mu.Unlock()
	online := make(map[string]int, len(runtimes))
	for id, rt := range runtimes {
		online[id] = len(rt.h.presence.list())
	}
	return online
}

// lobbySort returns raw when the lobby offers that order, else the default.
func lobbySort(raw string) string {
	for _, option := range pages.LobbySorts {
		if option.Value == raw {
			return raw
		}
	}
	return pages.LobbySorts[0].Value
}

// searchLobby keeps the worlds whose slug or creator contains q, ignoring
// case.
func searchLobby(worlds []pages.AppWorld, q string) []pages.AppWorld {
	if q == "" {
		return worlds
	}
	needle := strings.ToLower(q)
	var found []pages.AppWorld
	for _, world := range worlds {
		if strings.Contains(strings.ToLower(world.Slug), needle) ||
			strings.Contains(strings.ToLower(world.CreatorName), needle) ||
			strings.Contains(strings.ToLower(world.CreatorUsername), needle) {
			found = append(found, world)
		}
	}
	return found
}

// sortLobby orders the cards by one of the lobby's sorts, highest or newest
// first, and by slug on a tie.
func sortLobby(worlds []pages.AppWorld, by string) {
	sort.SliceStable(worlds, func(i, j int) bool {
		left, right := worlds[i], worlds[j]
		switch by {
		case "active":
			if !left.LastActiveAt.Equal(right.LastActiveAt) {
				return left.LastActiveAt.After(right.LastActiveAt)
			}
		case "votes":
			if left.Upvotes != right.Upvotes {
				return left.Upvotes > right.Upvotes
			}
		case "new":
			if !left.CreatedAt.Equal(right.CreatedAt) {
				return left.CreatedAt.After(right.CreatedAt)
			}
		case "online":
			if left.Online != right.Online {
				return left.Online > right.Online
			}
		case "posts":
			if left.PostCount != right.PostCount {
				return left.PostCount > right.PostCount
			}
		}
		return left.Slug < right.Slug
	})
}

// lobbyPath is the lobby URL for a search, a sort and a just created world,
// without the defaults.
func lobbyPath(q, sortBy, created string) string {
	query := url.Values{}
	if q != "" {
		query.Set("q", q)
	}
	if sortBy != pages.LobbySorts[0].Value {
		query.Set("sort", sortBy)
	}
	if created != "" {
		query.Set("created", created)
	}
	if len(query) == 0 {
		return "/"
	}
	return "/?" + query.Encode()
}

// UpvoteWorld sets the reader's vote on a world to the posted state: up=1
// votes, up=0 takes the vote back, so a repeated post changes nothing. A
// plain form returns to the card in the same lobby URL. A Datastar request
// gets the card patched in place, or in vote order the whole matching grid in
// its new order, and the lobby's status line cleared. A refused Datastar vote
// gets its reason in that status line instead.
func (a *App) UpvoteWorld(w http.ResponseWriter, r *http.Request) {
	if isDatastar(r) && !csrfOK(r) {
		a.lobbyStatus(w, r, "this page is out of date. reload it and vote again.")
		return
	}
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		a.voteRefused(w, r, http.StatusBadRequest, "Bad form", "that vote did not go through.")
		return
	}
	up := r.PostFormValue("up")
	if up != "0" && up != "1" {
		a.voteRefused(w, r, http.StatusBadRequest, "Bad vote", "that vote did not go through.")
		return
	}
	ctx := r.Context()
	p := principalFrom(r)
	slug := chi.URLParam(r, "slug")
	world, err := a.reg.GetWorldBySlug(ctx, slug)
	if err == nil && world.Status != registry.WorldReady {
		err = registry.ErrNotFound
	}
	if err == nil {
		err = a.reg.SetWorldUpvote(ctx, world.ID, p.IdentityID, up == "1")
	}
	if errors.Is(err, registry.ErrNotFound) {
		a.voteRefused(w, r, http.StatusNotFound, "404 page not found",
			"that world is gone. reload the page.")
		return
	}
	if err != nil {
		a.logger.Error("Failed to set a world upvote", slog.Any("error", err))
		a.voteRefused(w, r, http.StatusInternalServerError, "Could not save the vote",
			"could not save the vote. try again.")
		return
	}

	q := strings.TrimSpace(r.PostFormValue("q"))
	sortBy := lobbySort(r.PostFormValue("sort"))
	created := r.PostFormValue("created")
	if !isDatastar(r) {
		http.Redirect(
			w,
			r,
			lobbyPath(q, sortBy, created)+"#world-"+url.PathEscape(slug),
			http.StatusSeeOther,
		)
		return
	}

	// Only vote order moves cards when a vote changes, so any other order
	// reads and patches the one card.
	cards := a.lobbyWorlds(r, []registry.World{*world})
	patch := []datastar.PatchElementOption{
		datastar.WithSelectorID("world-" + slug),
		datastar.WithModeOuter(),
	}
	if sortBy == "votes" {
		rows, err := a.reg.ListReadyWorlds(ctx)
		if err != nil {
			a.logger.Error("Failed to list worlds", slog.Any("error", err))
			a.lobbyStatus(w, r, "the vote is saved, but the list did not load. reload the page.")
			return
		}
		cards = searchLobby(a.lobbyWorlds(r, rows), q)
		sortLobby(cards, sortBy)
		// The grid has no id, so the patch names it as the element that holds
		// this card. Morphing its children moves each card, kept by its id, to
		// its new rank.
		patch = []datastar.PatchElementOption{
			datastar.WithSelector("div:has(> #world-" + slug + ")"),
			datastar.WithModeInner(),
		}
	}
	view := pages.AppView{
		Admin:       p.Admin,
		CSRF:        p.CSRFToken,
		Query:       q,
		Sort:        sortBy,
		CreatedSlug: created,
	}
	var b strings.Builder
	for _, card := range cards {
		if err := pages.LobbyWorldCard(view, card).Render(ctx, &b); err != nil {
			a.logger.Error("Failed to render a world card", slog.Any("error", err))
			a.lobbyStatus(w, r, "the vote is saved, but the card did not load. reload the page.")
			return
		}
	}
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElements(b.String(), patch...); err != nil {
		a.logger.Error(
			"Failed to patch a world card",
			slog.Any("error", err),
			slog.String("slug", slug),
		)
		return
	}
	a.patchLobbyStatus(sse, r, "")
}

// voteRefused answers a vote that did not count. A plain form gets the status
// page; a Datastar vote gets message in the lobby's status line, since the
// client reads only a 200 answer.
func (a *App) voteRefused(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	plain, message string,
) {
	if isDatastar(r) {
		a.lobbyStatus(w, r, message)
		return
	}
	http.Error(w, plain, status)
}

// lobbyStatus answers a Datastar request with message in the lobby's status
// line.
func (a *App) lobbyStatus(w http.ResponseWriter, r *http.Request, message string) {
	a.patchLobbyStatus(datastar.NewSSE(w, r), r, message)
}

// lobbySessionEnded answers a Datastar vote or search whose session ended with
// a sign-in link in the lobby's status line.
func (a *App) lobbySessionEnded(w http.ResponseWriter, r *http.Request) {
	var b strings.Builder
	if err := pages.LobbySessionEnded().Render(r.Context(), &b); err != nil {
		a.logger.Error("Failed to render the lobby status", slog.Any("error", err))
		return
	}
	if err := datastar.NewSSE(w, r).PatchElements(b.String()); err != nil {
		a.logger.Error("Failed to patch the lobby status", slog.Any("error", err))
	}
}

// patchLobbyStatus patches the lobby's status line to message; "" clears it.
func (a *App) patchLobbyStatus(
	sse *datastar.ServerSentEventGenerator,
	r *http.Request,
	message string,
) {
	var b strings.Builder
	if err := pages.LobbyStatus(message).Render(r.Context(), &b); err != nil {
		a.logger.Error("Failed to render the lobby status", slog.Any("error", err))
		return
	}
	if err := sse.PatchElements(b.String()); err != nil {
		a.logger.Error("Failed to patch the lobby status", slog.Any("error", err))
	}
}

func appWorld(world registry.World, r *http.Request, cfg Config) pages.AppWorld {
	return pages.AppWorld{
		ID:        world.ID,
		Slug:      world.Slug,
		Status:    world.Status,
		CreatedAt: world.CreatedAt,
		WorldURL:  playOrigin(r, cfg) + "/worlds/" + url.PathEscape(world.Slug) + "/",
	}
}
