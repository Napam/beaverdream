package handlers

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/env"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
)

const (
	// roomLimit is the smallest number of turns the model reads back. The
	// query limit is the larger of this and the turn backstop, so the log
	// never drops its oldest line before compaction folds it in. A sliding
	// start would lose those turns and the cached prompt prefix every turn.
	roomLimit = 2000
	// defaultCompactAfterTurns is the backstop for many very short turns.
	defaultCompactAfterTurns = 10_000
	// compactMaxTurns caps one summarizer input, so a large backlog is folded
	// in several changesets instead of one call that overflows the model.
	compactMaxTurns = 1000
	// compactMaxChunks bounds the summarizer calls in one changeset.
	compactMaxChunks = 8
	// summarizeTimeout is separate from the changeset budget so a slow summary
	// cannot starve the rewrite that follows it.
	summarizeTimeout = 5 * time.Minute
	// draftEvery bounds how often a streaming round repaints the admin panel.
	// A fast model sends dozens of chunks a second; the panel needs a few.
	draftEvery = 100 * time.Millisecond
	// personaName is the webmaster's name on the page. Reply rows stored
	// before the rename carry the role word "webmaster"; the kind tells them
	// apart, so they show the current name without a data migration.
	personaName = "Naps"
)

// changesetTimeout bounds one model call sequence. It is a backstop: a quiet
// stream is cut by the idle limits long before. A whole legal page is about
// 17 minutes of generation, and a few rounds follow it. TURN_TIMEOUT
// overrides it for a provider that is slower still.
var changesetTimeout = env.GetEnvPositiveDuration("TURN_TIMEOUT", time.Hour)

// Config holds the environment knobs one world's handlers enforce.
type Config struct {
	// AppPort and AppURL locate the management plane for world links. Empty
	// AppURL derives the origin from the request's host and AppPort.
	AppPort string
	AppURL  string
	// AppSessionTTL and PlaySessionTTL are the cookie lifetimes. Zero means a
	// browser-session cookie.
	AppSessionTTL  time.Duration
	PlaySessionTTL time.Duration
	// PlayPort and PlayURL locate the world for the admin panel.
	PlayPort string
	PlayURL  string
	// SecureCookies makes every session cookie Secure and names them with the
	// __Host- prefix. It is decided once at startup and never from a request.
	SecureCookies bool
	// CompactAfterTokens is the estimated whole-prompt size that triggers
	// compaction. Zero uses webmaster.CompactAfterTokens.
	CompactAfterTokens int
	// CompactAfterTurns is the turn-count backstop for very short turns.
	// Zero uses the default.
	CompactAfterTurns int
	// DatastarSrc is the script path the world loads Datastar from, content
	// hashed in production. Empty uses webmaster.DatastarPath.
	DatastarSrc string
	// ThreeSrc is the path the import map gives "three", content hashed in
	// production. Empty uses webmaster.ThreePath.
	ThreeSrc string
	// ThreeAddonsSrc is the path the import map gives "three/addons". Empty
	// uses webmaster.ThreeAddonsPath.
	ThreeAddonsSrc string
	// ZzfxSrc is the path the import map gives "zzfx". Empty uses
	// webmaster.ZzfxPath.
	ZzfxSrc string
}

// Deps is everything one world's handlers need. The world is already open and
// migrated when New is called.
type Deps struct {
	Logger   *slog.Logger
	Registry *registry.Registry
	World    registry.World
	DB       *sql.DB
	Queries  *sqlc.Queries
	Runner   *webmaster.ChangesetRunner
	Config   Config
	Budget   registry.Budget
	// ModelSem caps model turns across every loaded world. Nil means no cap.
	ModelSem chan struct{}
}

// runState is what the live endpoint and the admin panel show while a
// changeset is in flight. Messages is the conversation so far, the prompt and
// every finished round, and Draft is the round the model is writing now, so
// the turn inspector can follow the turn before it is stored. /version is
// public and carries this as JSON, so model text stays out of it.
type runState struct {
	Origin     string              `json:"origin"`
	Authors    []string            `json:"authors,omitempty"`
	Round      int                 `json:"round"`
	Since      time.Time           `json:"since"`
	TurnID     int64               `json:"turn_id,omitempty"`
	RoundSince time.Time           `json:"-"`
	Messages   []webmaster.Message `json:"-"`
	Draft      *webmaster.Draft    `json:"-"`
	RoundDone  bool                `json:"-"`
	// Finishing is true once the model is done and the turn is being stored.
	// A stop after that point would change nothing but the label.
	Finishing bool `json:"-"`
}

// Handlers serves the world and the admin panel.
type Handlers struct {
	logger *slog.Logger
	reg    *registry.Registry
	// world is the row this runtime serves. It is an atomic pointer because a
	// rename swaps the slug while requests and streams keep using the runtime.
	world   atomic.Pointer[registry.World]
	db      *sql.DB
	queries *sqlc.Queries
	runner  *webmaster.ChangesetRunner
	cfg     Config
	budget  registry.Budget
	// modelSem is the instance-wide model turn limiter shared by every world.
	modelSem chan struct{}

	// hub tells the open pages' live streams what changed. Every write to
	// the world publishes; the streams do the reading.
	hub *hub

	// mu serializes changesets. One process, one site: a second changeset
	// waiting beats two of them writing versions over each other.
	mu sync.Mutex

	// stateMu serializes shared-state writes, so two clicks cannot read the
	// same counter and write the same next value.
	stateMu sync.Mutex

	// journalClears counts admin clears of a journal key. A stream that has
	// seen fewer tells its page to read its feeds again, because a clear can
	// leave the newest row id where it was and the page would never notice.
	journalClears atomic.Int64
	// holdingsGen counts writes to state_holdings; holders caches the top
	// lists for one generation.
	holdingsGen atomic.Int64
	holders     holdersCache

	// The worker coalesces posts that arrive while a changeset is running, so
	// a burst becomes one rewrite instead of a queue of them.
	liveMu  sync.Mutex
	version int64
	pending []sqlc.Post
	// waiting holds the admin instructions that have been sent and are
	// waiting for the changeset lock, so the panel can show them queued.
	waiting     []waitingInstruction
	running     *runState
	lastError   string
	lastStateAt map[string]time.Time
	// now is the clock of visitor ops, income and the holding reads. Tests
	// replace it.
	now func() time.Time
	// stateCooldown is the gap between one browser's writes to one key.
	stateCooldown time.Duration
	journalBucket map[string]*journalBucket
	// alertSeen collapses repeated browser errors into one event each.
	alertSeen map[string]time.Time
	// draftQueued is true while a draft publish waits out draftEvery.
	draftQueued bool
	// cancelRun stops the model call in flight; stopped counts the resets
	// that have not finished yet, so overlapping resets keep work paused.
	// Both guarded by liveMu.
	cancelRun context.CancelCauseFunc
	stopped   int
	wake      chan struct{}
	stop      chan struct{}
	closeOnce sync.Once
	workerWG  sync.WaitGroup

	compactAfterTokens int
	compactAfterTurns  int
	// pageOverBudget makes the "page alone is too big" log fire once per
	// stretch. Guarded by mu.
	pageOverBudget bool
}

// worldInfo returns the registry row this runtime serves. Callers read it per
// request, never cache it, because a rename replaces it.
func (h *Handlers) worldInfo() registry.World {
	if w := h.world.Load(); w != nil {
		return *w
	}
	return registry.World{}
}

// setWorld replaces the row the runtime serves. A rename uses it so open
// requests and streams see the new slug without dropping queued work.
func (h *Handlers) setWorld(w registry.World) {
	h.world.Store(&w)
}

// New wires one world's handlers.
func New(d Deps) *Handlers {
	h := &Handlers{
		logger:        d.Logger,
		reg:           d.Registry,
		db:            d.DB,
		queries:       d.Queries,
		runner:        d.Runner,
		cfg:           d.Config,
		budget:        d.Budget,
		modelSem:      d.ModelSem,
		hub:           newHub(),
		lastStateAt:   make(map[string]time.Time),
		stateCooldown: stateCooldown,
		now:           time.Now,
		journalBucket: make(map[string]*journalBucket),
		alertSeen:     make(map[string]time.Time),
		wake:          make(chan struct{}, 1),
		stop:          make(chan struct{}),

		compactAfterTokens: d.Config.CompactAfterTokens,
		compactAfterTurns:  d.Config.CompactAfterTurns,
	}
	h.setWorld(d.World)

	if h.cfg.AppPort == "" {
		h.cfg.AppPort = "6930"
	}
	if h.cfg.PlayPort == "" {
		h.cfg.PlayPort = "6932"
	}
	if h.compactAfterTokens <= 0 {
		h.compactAfterTokens = webmaster.CompactAfterTokens
	}
	if h.compactAfterTurns <= 0 {
		h.compactAfterTurns = defaultCompactAfterTurns
	}
	if site, err := d.Queries.CurrentSite(context.Background()); err == nil {
		h.version = site.ID
	}
	// A turn that was running when the process died never finished. Mark it
	// so it cannot be read back as something the webmaster said.
	if err := d.Queries.FailRunningTurns(context.Background()); err != nil {
		d.Logger.Error("Failed to close interrupted turns", slog.Any("error", err))
	}
	d.Runner.OnRound = h.setRunningRound
	d.Runner.OnRoundDone = h.logRoundDone
	d.Runner.OnDraft = h.setDraft
	d.Runner.OnMessage = h.addRunMessage
	d.Runner.OnSay = h.say
	h.workerWG.Add(1)
	go func() {
		defer h.workerWG.Done()
		h.worker()
	}()
	return h
}

// Close stops the background workers and waits for them to finish. Tests call
// it; the server can too.
func (h *Handlers) Close() {
	h.closeOnce.Do(func() {
		close(h.stop)
		h.workerWG.Wait()
	})
}

func siteFromRow(row sqlc.SiteVersion) webmaster.Site {
	return webmaster.Site{
		Version:       row.ID,
		CSS:           row.Css,
		HTML:          row.Html,
		StateSchema:   row.StateSchema,
		JournalSchema: row.JournalSchema,
	}
}

// siteWithShared attaches the model-declared shared state and journal to a
// version before it is rendered or sent to the model.
func (h *Handlers) siteWithShared(ctx context.Context, row sqlc.SiteVersion) webmaster.Site {
	site := siteFromRow(row)
	site.Journal = h.journalState(ctx, row.JournalSchema)
	schema := parseStateSchema(row.StateSchema)
	if len(schema) == 0 {
		return site
	}

	rows, err := h.queries.ListSharedState(ctx)
	if err != nil {
		h.logger.Error("Failed to load shared state", slog.Any("error", err))
		return site
	}
	site.Shared = stateValues(schema, rows)
	return site
}

func sameSiteContent(a, b sqlc.SiteVersion) bool {
	return a.Css == b.Css &&
		a.Html == b.Html &&
		normalizeSchema(a.StateSchema) == normalizeSchema(b.StateSchema) &&
		normalizeSchema(a.JournalSchema) == normalizeSchema(b.JournalSchema)
}

// normalizeSchema keeps an empty schema as a valid JSON object.
func normalizeSchema(schema string) string {
	if strings.TrimSpace(schema) == "" {
		return "{}"
	}
	return schema
}

// authorName resolves a stored identity id to the display name the world and
// the model read. A missing or disabled identity keeps the id, so a world
// restored without its registry still shows something.
func (h *Handlers) authorName(ctx context.Context, id string) string {
	if id == "" || h.reg == nil {
		return id
	}
	switch id {
	case "admin", "browser", "server", "webmaster":
		return id
	}
	identity, err := h.reg.GetIdentity(ctx, id)
	if err != nil || identity.Disabled() || identity.DisplayName == "" {
		return id
	}
	return identity.DisplayName
}

// turnAuthorName resolves a room-log author. A changeset already stores
// display names; a post or reply stores the identity id.
func (h *Handlers) turnAuthorName(ctx context.Context, kind, author string) string {
	switch kind {
	case webmaster.TurnPost:
		return h.authorName(ctx, author)
	case webmaster.TurnReply:
		return h.replyAuthor(ctx, author)
	}
	return author
}

// replyAuthor names the webmaster on the page. A legacy reply row stores the
// role word, so it reads as the current name.
func (h *Handlers) replyAuthor(ctx context.Context, author string) string {
	if author == "webmaster" {
		return personaName
	}
	return h.authorName(ctx, author)
}

func (h *Handlers) postFromRow(ctx context.Context, row sqlc.Post) webmaster.Post {
	author := h.authorName(ctx, row.Author)
	if row.Kind == webmaster.TurnReply {
		author = h.replyAuthor(ctx, row.Author)
	}
	return webmaster.Post{
		ID:       row.ID,
		Author:   author,
		AuthorID: row.Author,
		Body:     row.Body,
		When:     formatWhen(row.CreatedAt),
		Kind:     row.Kind,
	}
}

// logRead logs a query that failed on a request's context, unless the client
// left first. A closed tab or a reload cancels its streams and reads, which is
// the page working as intended, not a server fault. A deadline still logs: no
// read has one today, and a slow query should stay visible if one is added.
func (h *Handlers) logRead(message string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	h.logger.Error(message, slog.Any("error", err))
}

// createdPost adapts the insert row to the view model the rest of the handler
// already speaks.
func createdPost(row sqlc.CreatePostRow) sqlc.Post {
	return sqlc.Post(row)
}

// formatWhen turns the stored timestamp into something short enough for a
// post header.
func formatWhen(s string) string {
	return webmaster.FormatWhen(s)
}

// recentPosts returns the newest limit posts, oldest first, which is the order
// both the page and the prompt want.
func (h *Handlers) recentPosts(ctx context.Context, limit int64) ([]sqlc.Post, error) {
	rows, err := h.queries.ListRecentPosts(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent posts: %w", err)
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

// adminAuthor is how the panel names an admin instruction's sender: the role
// word and the signed-in display name. The model prompt and the room log keep
// the bare role, which no visitor can claim.
func adminAuthor(ctx context.Context) string {
	p, _ := ctx.Value(principalKey{}).(*principal)
	if p == nil || p.DisplayName == "" {
		return "admin"
	}
	return "admin (" + p.DisplayName + ")"
}

// runChangeset runs one admin changeset and waits for it. It takes h.mu, then starts
// the timeout, so time spent queued behind another changeset does not eat the
// model's budget.
func (h *Handlers) runChangeset(
	ctx context.Context,
	origin string,
	instruction string,
	triggerPost *sqlc.Post,
) (webmaster.Result, error) {
	var triggers []sqlc.Post
	if triggerPost != nil {
		triggers = []sqlc.Post{*triggerPost}
	}
	return h.runChangesetBatch(ctx, origin, instruction, triggers)
}

// runChangesetBatch is runChangeset for a set of triggers: a coalesced burst, or the posts
// a retried turn answered.
func (h *Handlers) runChangesetBatch(
	ctx context.Context,
	origin string,
	instruction string,
	triggers []sqlc.Post,
) (webmaster.Result, error) {
	sender := adminAuthor(ctx)
	if origin == "admin" {
		h.addWaiting(instruction, sender)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if origin == "admin" {
		h.removeWaiting(instruction, sender)
	}
	return h.runChangesetLocked(ctx, origin, instruction, triggers)
}

// waitingInstruction is an admin instruction queued behind a running turn,
// with the sender the panel names on its row.
type waitingInstruction struct {
	Text   string
	Author string
}

// addWaiting and removeWaiting show an admin instruction as queued while it
// waits for the changeset lock behind a running turn.
func (h *Handlers) addWaiting(instruction, author string) {
	h.liveMu.Lock()
	h.waiting = append(h.waiting, waitingInstruction{Text: instruction, Author: author})
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

func (h *Handlers) removeWaiting(instruction, author string) {
	h.liveMu.Lock()
	for i, item := range h.waiting {
		if item.Text == instruction && item.Author == author {
			h.waiting = append(h.waiting[:i], h.waiting[i+1:]...)
			break
		}
	}
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

// runChangesetLocked runs one changeset with h.mu held. A caller that has to read the
// rows behind the triggers takes the lock itself, so a reset cannot slip
// between the read and the run.
func (h *Handlers) runChangesetLocked(
	ctx context.Context,
	origin string,
	instruction string,
	triggers []sqlc.Post,
) (webmaster.Result, error) {
	ctx, cancel := changesetContext(ctx)
	defer cancel(nil)
	if !h.startRun(cancel) {
		return webmaster.Result{}, errors.New("the world is resetting")
	}
	defer h.clearRun()

	runAuthors := postAuthors(triggers)
	if origin == "admin" {
		runAuthors = []string{adminAuthor(ctx)}
	}
	h.beginRun(origin, runAuthors)
	res, err := h.runChangesetHeld(ctx, origin, instruction, triggers)
	h.endRun(err)
	return res, err
}

// runChangesetHeld is runChangeset with h.mu already held. triggerPosts is empty for admin
// instructions, which never become posts. A burst arrives as several triggers.
// On a model error the site is left alone; a partial rewrite is worse than no
// rewrite.
func (h *Handlers) runChangesetHeld(
	ctx context.Context,
	origin string,
	instruction string,
	triggerPosts []sqlc.Post,
) (webmaster.Result, error) {
	batchStart := time.Now()
	current, err := h.queries.CurrentSite(ctx)
	if err != nil {
		return webmaster.Result{}, fmt.Errorf("current site: %w", err)
	}

	triggers := make([]webmaster.Post, 0, len(triggerPosts))
	for _, post := range triggerPosts {
		triggers = append(triggers, h.postFromRow(ctx, post))
	}
	if len(triggers) == 0 {
		triggers = []webmaster.Post{{Author: "admin", Body: instruction}}
	}

	// Reserving the turn before reading the log is what makes the transcript
	// honest: posts that arrive during this run get a higher id, so the next
	// turn sees them after this one, where they belong.
	//
	// The author column names who the turn answers, so the admin panel can
	// tell turns apart after they finish.
	turnBody := ""
	if origin == "admin" {
		turnBody = instruction
	}
	authors := []string{adminAuthor(ctx)}
	if origin != "admin" && len(triggerPosts) > 0 {
		authors = h.postAuthorNames(ctx, triggerPosts)
	}
	var turn sqlc.Turn
	err = h.inTx(ctx, func(q *sqlc.Queries) error {
		var err error
		turn, err = q.StartTurn(ctx, sqlc.StartTurnParams{
			Kind:   webmaster.TurnChangeset,
			Author: strings.Join(authors, ", "),
			Body:   turnBody,
		})
		if err != nil {
			return err
		}
		for _, post := range triggerPosts {
			err = q.AddTurnTrigger(ctx, sqlc.AddTurnTriggerParams{
				TurnID: turn.ID,
				PostID: post.ID,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return webmaster.Result{}, fmt.Errorf("start turn: %w", err)
	}
	h.setRunningTurn(turn.ID)

	postIDs := make([]int64, 0, len(triggers))
	for _, post := range triggers {
		if post.ID > 0 {
			postIDs = append(postIDs, post.ID)
		}
	}
	startAttrs := []any{
		slog.Int64("turn_id", turn.ID),
		slog.String("origin", origin),
		slog.Int("posts", len(postIDs)),
		slog.Any("post_ids", postIDs),
		slog.Any("authors", authors),
	}
	if origin == "admin" {
		startAttrs = append(startAttrs, slog.String("instruction", instruction))
	}
	h.logger.Info("Changeset started", startAttrs...)

	// A turn that never reaches the finish transaction must not stay
	// "running": the next prompt would treat it as a turn in flight forever.
	finished := false
	defer func() {
		if finished {
			return
		}
		closeCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			10*time.Second,
		)
		defer cancel()
		h.liveMu.Lock()
		var messages []webmaster.Message
		if h.running != nil && h.running.TurnID == turn.ID {
			messages = h.running.Messages
		}
		h.liveMu.Unlock()
		if len(messages) > 0 {
			h.saveRunningMessages(turn.ID, messages)
		}
		if err := h.queries.FailTurn(closeCtx, sqlc.FailTurnParams{
			ErrorText: "the changeset did not finish",
			ID:        turn.ID,
		}); err != nil {
			h.logger.Error(
				"Failed to close an unfinished turn",
				slog.Int64("turn_id", turn.ID),
				slog.Any("error", err),
			)
		}
	}()

	currentSite := h.siteWithShared(ctx, current)
	currentSite.JournalRulesUsed = h.journalRulesUsed(ctx)
	currentSite.Holdings = h.holdingTotals(ctx)
	if seed, err := h.queries.SeedSiteVersion(ctx); err == nil {
		currentSite.Plain = sameSiteContent(current, seed)
	}
	if count, err := h.queries.CountChangedSinceHeal(ctx); err == nil {
		currentSite.ChangesSinceHeal = int(count)
	}

	room, err := h.roomFor(ctx, turn.ID)
	if err != nil {
		return webmaster.Result{}, err
	}
	// What visitors did on the page being replaced is the only report the
	// model gets from the browser. A version with no counters adds nothing.
	room.Play = h.versionPlay(ctx, current)

	if !h.acquireModel(ctx) {
		return webmaster.Result{}, ctx.Err()
	}
	start := time.Now()
	res, mutErr := h.runner.RunPosts(ctx, currentSite, room, triggers)
	elapsed := time.Since(start).Milliseconds()
	h.releaseModel()
	h.setFinishing()

	if mutErr != nil {
		res.Changed = false
	}

	status := "silent"
	switch {
	case res.Changed:
		status = "changed"
	case res.Done:
		status = "kept"
	}
	if mutErr != nil {
		status = "error"
	}

	// A turn that ran out of rounds without done is the one case where the
	// reason line is the only clue, so say what the last round was doing.
	if mutErr == nil && !res.Done {
		h.logger.Warn("Changeset ended without done",
			slog.Int64("turn_id", turn.ID),
			slog.Int("rounds", len(res.Rounds)),
			slog.Int("max_rounds", h.runner.MaxRounds()),
			slog.String("status", status),
			slog.String("reason", res.Reason),
			slog.Bool("changed", res.Changed),
			slog.String("last_round", lastRoundLine(res)),
		)
	}

	// Notes survive a turn that changed nothing, and a failed turn: they are
	// the webmaster's memory, not part of the page.
	notes := room.Notes
	if res.Notes != nil {
		notes = *res.Notes
	}

	messagesJSON := "[]"
	if data, err := json.Marshal(res.Messages); err != nil {
		h.logger.Error("Failed to marshal changeset messages", slog.Any("error", err))
	} else {
		messagesJSON = string(data)
	}
	errorText := ""
	if mutErr != nil {
		errorText = mutErr.Error()
		if errors.Is(context.Cause(ctx), errAdminStop) {
			errorText = errAdminStop.Error()
			mutErr = errAdminStop
		}
	}

	// The version and the finished turn land together, so a reader never sees
	// a "changed" turn without its page, or a page with no explanation. The
	// write uses a detached context: on a model timeout the changeset context
	// is already dead, and the record of the failure still has to land.
	finishCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		10*time.Second,
	)
	defer cancel()

	// A reply goes on the page from any turn that did not fail. A silent turn
	// can carry one: its done was deferred and never called again, and the
	// reply it gave is still what the visitors asked for. It is written last
	// in the transaction, so it takes the newest id and reaches every open
	// page past posts that arrived while the turn ran.
	reply := ""
	if status != "error" {
		reply = res.Reply
	}
	var versionID sql.NullInt64
	txErr := h.inTx(finishCtx, func(q *sqlc.Queries) error {
		if res.Changed {
			version, err := insertVersion(finishCtx, q, sqlc.CreateSiteVersionParams{
				Css:           res.Site.CSS,
				Html:          res.Site.HTML,
				StateSchema:   normalizeSchema(res.Site.StateSchema),
				JournalSchema: normalizeSchema(res.Site.JournalSchema),
				TurnID:        sql.NullInt64{Int64: turn.ID, Valid: true},
				Reason:        res.Reason,
			})
			if err != nil {
				return err
			}
			versionID = sql.NullInt64{Int64: version.ID, Valid: true}
		}
		if err := q.FinishTurn(finishCtx, sqlc.FinishTurnParams{
			Said:       res.Reason,
			Changes:    res.Changes,
			Notes:      notes,
			Status:     status,
			ErrorText:  errorText,
			Messages:   messagesJSON,
			DurationMs: elapsed,
			ID:         turn.ID,
		}); err != nil {
			return err
		}
		if reply == "" {
			return nil
		}
		_, err := q.CreateReply(finishCtx, reply)
		return err
	})
	var postToVersion time.Duration
	if txErr != nil {
		mutErr = fmt.Errorf("store turn: %w", txErr)
		status = "error"
	} else {
		finished = true
		// Usage is charged after the world commit, never inside it: the two
		// files cannot share a transaction. A crash here loses one turn's
		// charge, which is the accepted gap. Admin turns and admin-authored
		// shares are exempt in the registry.
		h.recordUsage(ctx, origin, triggerPosts, turn.ID, res)
		// The lobby's cache follows the page and the turn. A new version
		// clears the alerts that were open against the old page; a kept,
		// silent or failed turn leaves them standing.
		pageBytes := len(currentSite.CSS) + len(currentSite.HTML)
		if versionID.Valid {
			pageBytes = len(res.Site.CSS) + len(res.Site.HTML)
		}
		h.recordWorldHealth(finishCtx, status, pageBytes, versionID.Valid)
		// The conversation is stored now, so the inspector can drop the live
		// rounds before compaction runs.
		h.finishRunningTurn()
		if reply != "" {
			h.hub.publish(topicPosts)
		}
		if versionID.Valid {
			h.setVersion(versionID.Int64)
			if oldest, ok := oldestPostTime(triggerPosts); ok {
				postToVersion = time.Since(oldest)
			}
			if what := webmaster.PostsSwallowedBy(res.Site); what != "" {
				h.logger.Warn("The new page hides its posts",
					slog.Int64("version_id", versionID.Int64),
					slog.String("cause", what),
				)
			}
		}
	}

	// Compaction runs after the turn has landed, so a slow summary delays the
	// next turn rather than this one's page. It is best effort: a failed
	// summary must not take the changeset down with it, and the same turns are
	// retried next time. The page the next turn reads counts against the
	// budget. The changeset deadline may already be spent, so compaction runs
	// on its own clock; summarize bounds each model call.
	//
	// A reset cancels this turn and then waits for the lock. Summarizing turns
	// the reset is about to delete would put a model call back in that wait,
	// so a canceled turn skips it.
	nextPage := currentSite
	if res.Changed {
		nextPage = res.Site
	}
	compactStart := time.Now()
	if ctx.Err() != context.Canceled {
		if err := h.compactRoom(
			context.WithoutCancel(ctx),
			turn.ID,
			int64(webmaster.PageRunes(nextPage)),
			promptChargeFromMessages(messagesJSON),
		); err != nil {
			h.logger.Error("Failed to compact the room", slog.Any("error", err))
		}
	}
	compactMs := time.Since(compactStart).Milliseconds()

	attrs := []any{
		slog.Int64("turn_id", turn.ID),
		slog.String("origin", origin),
		slog.String("status", status),
		slog.Int64("version_id", versionID.Int64),
		slog.Int64("duration_ms", elapsed),
		slog.String("said", res.Reason),
		slog.Int("reply_runes", utf8.RuneCountInString(reply)),
		slog.String("changes", res.Changes),
	}
	attrs = append(attrs, roundAttrs(res)...)
	attrs = append(attrs,
		slog.Int("summary_runes", utf8.RuneCountInString(room.Summary)),
		slog.Int("notes_runes", utf8.RuneCountInString(room.Notes)),
		slog.Int("log_runes", webmaster.LogRunes(room.Log, triggerIDs(triggers))),
		slog.Int("page_runes", webmaster.PageRunes(currentSite)),
		slog.Int64("compact_ms", compactMs),
	)
	if oldest, ok := oldestPostTime(triggerPosts); ok {
		attrs = append(attrs,
			slog.Int64("queue_wait_ms", batchStart.Sub(oldest).Milliseconds()),
			slog.Int64("post_to_version_ms", postToVersion.Milliseconds()),
		)
	}
	h.logger.Info("Changeset finished", attrs...)

	return res, mutErr
}

// acquireModel takes the instance-wide model turn slot, or gives up when the
// turn is canceled while it waits. A nil semaphore means no cap.
func (h *Handlers) acquireModel(ctx context.Context) bool {
	if h.modelSem == nil {
		return true
	}
	select {
	case h.modelSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (h *Handlers) releaseModel() {
	if h.modelSem != nil {
		<-h.modelSem
	}
}

// recordUsage charges a finished post turn to the distinct identities that
// wrote the batch. It runs after the version and turn are committed. Admin
// instruction turns write nothing, and the registry skips admin shares. A
// failed turn that still stored its row is charged too, so a model that keeps
// failing cannot spend free tokens.
func (h *Handlers) recordUsage(
	ctx context.Context,
	origin string,
	triggers []sqlc.Post,
	turnID int64,
	res webmaster.Result,
) {
	world := h.worldInfo()
	if h.reg == nil || origin == "admin" || world.ID == "" {
		return
	}
	ids := postAuthorIDs(triggers)
	if len(ids) == 0 {
		return
	}
	var tokens int64
	for _, round := range res.Rounds {
		tokens += round.PromptTokens + round.CompletionTokens
	}
	if tokens <= 0 {
		return
	}
	chargeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := h.reg.RecordBatchUsage(chargeCtx, world.ID, tokens, ids, turnID); err != nil {
		h.logger.Error("Failed to charge turn usage",
			slog.Int64("turn_id", turnID),
			slog.Int64("tokens", tokens),
			slog.Any("error", err),
		)
	}
}

// roundAttrs sums the rounds of one changeset for the finish log. A done-only
// last round after earlier rounds is a round spent on one sentence, which the
// prompt asks the model to avoid.
func roundAttrs(res webmaster.Result) []any {
	var prompt, cached, rejected, truncated int64
	for _, round := range res.Rounds {
		prompt += round.PromptTokens
		cached += round.CachedTokens
		rejected += int64(round.Rejected)
		if round.FinishReason == "length" {
			truncated++
		}
	}
	doneOnly := false
	if n := len(res.Rounds); n > 1 {
		last := res.Rounds[n-1].Tools
		doneOnly = len(last) == 1 && last[0] == "done"
	}
	cacheRatio := 0.0
	if prompt > 0 {
		cacheRatio = math.Round(float64(cached)/float64(prompt)*100) / 100
	}
	return []any{
		slog.Int("rounds", len(res.Rounds)),
		slog.Int("done_round", res.DoneRound),
		slog.Bool("done", res.Done),
		slog.Bool("last_round_done_only", doneOnly),
		slog.Int64("rejected", rejected),
		slog.Int64("truncated_rounds", truncated),
		slog.Int64("prompt_tokens", prompt),
		slog.Float64("cached_ratio", cacheRatio),
	}
}

// lastRoundLine names what the final round called and what came back, so a
// turn that ran out of rounds says what the model was busy with.
func lastRoundLine(res webmaster.Result) string {
	if len(res.Rounds) == 0 {
		return ""
	}
	return strings.Join(res.Rounds[len(res.Rounds)-1].Outcomes, " | ")
}

// triggerIDs is the set of posts a turn answers, which the log skips.
func triggerIDs(triggers []webmaster.Post) map[int64]bool {
	ids := make(map[int64]bool, len(triggers))
	for _, trigger := range triggers {
		ids[trigger.ID] = true
	}
	return ids
}

// oldestPostTime is when the first post of a batch was written. Admin turns
// have no posts.
func oldestPostTime(posts []sqlc.Post) (time.Time, bool) {
	var oldest time.Time
	for _, post := range posts {
		created, err := time.Parse(time.RFC3339Nano, post.CreatedAt)
		if err != nil {
			continue
		}
		if oldest.IsZero() || created.Before(oldest) {
			oldest = created
		}
	}
	return oldest, !oldest.IsZero()
}

// promptCharge is what the provider reported for a finished turn's first round:
// the prompt tokens it charged and the runes that prompt held. Both are zero
// when nothing was reported, and then the rune estimate decides.
type promptCharge struct {
	tokens int64
	runes  int64
}

// promptChargeFromMessages reads the first assistant round that reported prompt
// tokens out of a stored turn conversation. That round's prompt is the turn's
// prompt, so it measures what the next turn sends; later rounds add their own
// tool results and would overshoot. A turn stored as "[]", a crash, a round
// with no stats or a mock that reports nothing leaves the charge zero, so
// compaction falls back to the rune estimate.
func promptChargeFromMessages(messagesJSON string) promptCharge {
	if messagesJSON == "" {
		return promptCharge{}
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		return promptCharge{}
	}
	for _, message := range messages {
		if message.Role != "assistant" || message.Stats == nil ||
			message.Stats.PromptTokens <= 0 {
			continue
		}
		charge := promptCharge{tokens: message.Stats.PromptTokens}
		if message.Stats.Trace != nil {
			charge.runes = int64(message.Stats.Trace.PromptRunes)
		}
		return charge
	}
	return promptCharge{}
}

// tokensFor turns a rune count into tokens with the charge's measured ratio
// when the provider reported one, and the old four-runes-per-token estimate
// otherwise. The unit it used rides along for the compaction log.
func (c promptCharge) tokensFor(runes int64) (int64, string) {
	if c.tokens > 0 && c.runes > 0 {
		return (runes*c.tokens + c.runes - 1) / c.runes, "reported prompt tokens"
	}
	return runes / 4, "rune estimate"
}

// compactRoom folds the uncompacted history before the turn id before into
// one summary when it reaches either the message or the token threshold. It
// measures the whole stretch, then folds it in chunks until it is under the
// threshold. After it runs, the next prompt starts from that summary and only
// the turns after it. The caller runs it once a turn has finished, so the
// finished turn itself stays in the next log.
//
// The token budget covers the whole prompt: the transcript plus pageRunes, the
// size of the page the next turn reads. The first decision uses the prompt
// tokens the provider charged for the first round of the finished turn, which
// is the only measure of the prompt that includes the cached system message
// without that turn's later rounds. Later chunks are measured with the ratio
// that charge implies. A charge of zero, from a mock or a crashed turn, keeps
// the old four-runes-per-token estimate.
//
// If the page alone fills the budget, compacting cannot help, so it logs once
// and leaves the history alone instead of summarizing on every turn.
func (h *Handlers) compactRoom(
	ctx context.Context,
	before int64,
	pageRunes int64,
	charge promptCharge,
) error {
	pageTokens, pageUnit := charge.tokensFor(pageRunes)
	if pageTokens >= int64(h.compactAfterTokens) {
		if !h.pageOverBudget {
			h.pageOverBudget = true
			h.logger.Info("The page alone exceeds the compaction budget; not compacting",
				slog.Int64("page_tokens", pageTokens),
				slog.String("tokens_unit", pageUnit),
				slog.Int("budget_tokens", h.compactAfterTokens),
			)
		}
		return nil
	}
	h.pageOverBudget = false

	from, previous, err := h.latestSummary(ctx)
	if err != nil {
		return err
	}
	upTo := before - 1
	// Queued posts have not had their turn yet; the next turn shows them as
	// NEW POST. Leave them out of the summary so they are not answered twice.
	if pending := h.oldestPendingID(); pending > 0 && pending-1 < upTo {
		upTo = pending - 1
	}
	if upTo <= from {
		return nil
	}

	for chunks := 0; chunks < compactMaxChunks; chunks++ {
		stats, err := h.queries.SummaryStats(ctx, sqlc.SummaryStatsParams{
			ID:   from,
			ID_2: upTo,
		})
		if err != nil {
			return fmt.Errorf("measure the room: %w", err)
		}
		if stats.Turns == 0 {
			return nil
		}
		chars := numericInt64(stats.Chars)
		tokens, unit := charge.tokensFor(chars + pageRunes)
		if chunks == 0 && charge.tokens > 0 {
			// The provider's own count for the first round that just ran
			// includes the system message and the new post, so it decides the
			// first question exactly; the estimate only measures the history.
			tokens, unit = charge.tokens, "reported prompt tokens"
		}
		if stats.Turns < int64(h.compactAfterTurns) &&
			tokens < int64(h.compactAfterTokens) {
			return nil
		}

		rows, err := h.queries.ListTurnsForSummary(ctx, sqlc.ListTurnsForSummaryParams{
			ID:    from,
			ID_2:  upTo,
			Limit: compactMaxTurns,
		})
		if err != nil {
			return fmt.Errorf("list turns to compact: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}

		turns := make([]webmaster.Turn, len(rows))
		for i, row := range rows {
			turns[i] = webmaster.Turn{
				ID:      row.ID,
				Kind:    row.Kind,
				Author:  h.turnAuthorName(ctx, row.Kind, row.Author),
				Body:    row.Body,
				Said:    row.Said,
				Changes: row.Changes,
				Status:  row.Status,
			}
		}

		text, err := h.summarize(ctx, previous, turns)
		if err != nil {
			return err
		}
		through := rows[len(rows)-1].ID
		if _, err := h.queries.CreateSummary(ctx, sqlc.CreateSummaryParams{
			ThroughTurnID: through,
			Text:          text,
		}); err != nil {
			return fmt.Errorf("store summary: %w", err)
		}

		h.logger.Info("Room compacted",
			slog.Int64("through_turn_id", through),
			slog.Int("turns", len(turns)),
			slog.Int64("estimated_tokens", tokens),
			slog.String("tokens_unit", unit),
		)

		from = through
		previous = text
		if len(rows) < compactMaxTurns {
			return nil
		}
	}
	return nil
}

// summarize gives the summarizer its own budget. It must not inherit an
// almost-expired changeset deadline, even though it still runs under h.mu.
func (h *Handlers) summarize(
	ctx context.Context,
	previous string,
	turns []webmaster.Turn,
) (string, error) {
	summaryCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		summarizeTimeout,
	)
	defer cancel()
	if !h.acquireModel(summaryCtx) {
		return "", summaryCtx.Err()
	}
	defer h.releaseModel()
	text, err := h.runner.Summarize(summaryCtx, previous, turns)
	if err != nil {
		return "", fmt.Errorf("summarize: %w", err)
	}
	return text, nil
}

// numericInt64 reads an aggregate that sqlc types as interface{}.
func numericInt64(value any) int64 {
	switch number := value.(type) {
	case int64:
		return number
	case int:
		return int64(number)
	case float64:
		return int64(number)
	}
	return 0
}

// latestSummary returns the compacted history and the last turn it covers.
func (h *Handlers) latestSummary(ctx context.Context) (int64, string, error) {
	row, err := h.queries.GetLatestSummary(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("load summary: %w", err)
	}
	return row.ThroughTurnID, row.Text, nil
}

// roomFor loads the conversation a turn is answering: the compacted history,
// the turns after it, and the webmaster's latest notes.
func (h *Handlers) roomFor(ctx context.Context, before int64) (webmaster.Room, error) {
	from, summary, err := h.latestSummary(ctx)
	if err != nil {
		return webmaster.Room{}, err
	}

	rows, err := h.queries.ListRoomLog(ctx, sqlc.ListRoomLogParams{
		ID:    from,
		ID_2:  before,
		Limit: int64(max(roomLimit, h.compactAfterTurns)),
	})
	if err != nil {
		return webmaster.Room{}, fmt.Errorf("list room log: %w", err)
	}
	turns := make([]webmaster.Turn, len(rows))
	for i, row := range rows {
		turns[len(rows)-1-i] = webmaster.Turn{
			ID:      row.ID,
			Kind:    row.Kind,
			Author:  h.turnAuthorName(ctx, row.Kind, row.Author),
			Body:    row.Body,
			Said:    row.Said,
			Changes: row.Changes,
			Status:  row.Status,
		}
		if row.VersionID.Valid {
			turns[len(rows)-1-i].VersionID = row.VersionID.Int64
		}
	}

	notes, err := h.queries.LatestNotes(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return webmaster.Room{}, fmt.Errorf("load notes: %w", err)
	}
	return webmaster.Room{Summary: summary, Log: turns, Notes: notes}, nil
}

// queuePost queues a post for the worker. Posts that arrive while a
// changeset is running are collected into the next one, so a burst becomes one
// rewrite rather than a long queue.
func (h *Handlers) queuePost(post sqlc.Post) {
	h.liveMu.Lock()
	h.addPending(post)
	pending := len(h.pending)
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)

	h.logger.Info("Post queued for a rewrite",
		slog.Int64("post_id", post.ID),
		slog.String("author", post.Author),
		slog.Int("pending", pending),
	)

	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// addPending keeps the queue in post id order. Concurrent requests store their
// post before they queue it, so arrival order need not match id order, and the
// batch cap must keep the newest ids. Needs h.liveMu.
func (h *Handlers) addPending(post sqlc.Post) {
	h.pending = append(h.pending, post)
	slices.SortStableFunc(h.pending, func(a, b sqlc.Post) int {
		return cmp.Compare(a.ID, b.ID)
	})
}

// worker is the single background runner. It drains the queue, runs one
// changeset for the batch, and goes back to waiting.
func (h *Handlers) worker() {
	for {
		select {
		case <-h.stop:
			return
		case <-h.wake:
		}
		h.runPending()
	}
}

func (h *Handlers) runPending() {
	// Take the changeset lock before looking at the queue. A reset that holds
	// the lock then clears pending, so its posts cannot run after the reset.
	h.mu.Lock()
	defer h.mu.Unlock()

	h.liveMu.Lock()
	if h.stopped > 0 {
		h.liveMu.Unlock()
		return
	}
	batch := h.pending
	h.pending = nil
	h.liveMu.Unlock()

	// A batch that turns out empty or capped never starts a run, so the
	// spinner hears about the drained queue here. A batch that runs is
	// published by beginRun, without a not-busy flash in between.
	batch = h.liveOnly(context.Background(), batch)
	if len(batch) == 0 {
		h.hub.publish(topicBusy)
		return
	}
	if len(batch) > maxBatchPosts {
		dropped := batch[:len(batch)-maxBatchPosts]
		droppedIDs := make([]int64, len(dropped))
		for i, post := range dropped {
			droppedIDs[i] = post.ID
		}
		h.logger.Warn("Queued posts dropped from the batch",
			slog.Int("dropped", len(dropped)),
			slog.Any("post_ids", droppedIDs),
			slog.Int("kept", maxBatchPosts),
		)
		batch = batch[len(batch)-maxBatchPosts:]
	}

	batchIDs := make([]int64, len(batch))
	for i, post := range batch {
		batchIDs[i] = post.ID
	}
	h.logger.Info("Changeset batch ready",
		slog.Int("posts", len(batch)),
		slog.Any("post_ids", batchIDs),
	)

	ctx, cancel := runContext(context.Background())
	if !h.startRun(cancel) {
		cancel(nil)
		return
	}
	h.beginRun("post", h.postAuthorNames(context.Background(), batch))
	_, err := h.runChangesetHeld(ctx, "post", "", batch)
	cancel(nil)
	h.clearRun()
	h.endRun(err)

	// A reset cancels the turn in flight on purpose, so that is not a failure.
	if err != nil && !errors.Is(err, context.Canceled) {
		h.logger.Error(
			"Changeset failed",
			slog.Int64("post_id", batch[len(batch)-1].ID),
			slog.Int("batch", len(batch)),
			slog.Any("error", err),
		)
	}
}

const maxBatchPosts = 10

// liveOnly drops queued posts that a reset deleted. Post ids are rewound by a
// reset, so an id alone proves nothing: the stored row must match the queued
// post on id, author, body and creation time. A different post that reuses the
// id has a different timestamp, or different text. Needs h.mu.
func (h *Handlers) liveOnly(ctx context.Context, batch []sqlc.Post) []sqlc.Post {
	kept := make([]sqlc.Post, 0, len(batch))
	for _, post := range batch {
		stored, err := h.queries.GetPost(ctx, post.ID)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				h.logger.Error("Failed to check a queued post",
					slog.Int64("post_id", post.ID), slog.Any("error", err))
			}
			continue
		}
		if stored != post {
			continue
		}
		kept = append(kept, post)
	}
	return kept
}

func postAuthors(posts []sqlc.Post) []string {
	seen := make(map[string]bool, len(posts))
	authors := make([]string, 0, len(posts))
	for _, post := range posts {
		author := post.Author
		if author == "" {
			author = "anon"
		}
		if seen[author] {
			continue
		}
		seen[author] = true
		authors = append(authors, author)
	}
	return authors
}

// postAuthorNames is postAuthors with identity ids resolved for the admin
// panel and the turn row. The room log reads names, never raw ids.
func (h *Handlers) postAuthorNames(ctx context.Context, posts []sqlc.Post) []string {
	ids := postAuthors(posts)
	for i, id := range ids {
		ids[i] = h.authorName(ctx, id)
	}
	return ids
}

// postAuthorIDs is the distinct stored identity ids of a batch, which budget
// usage charges. The empty author is nobody.
func postAuthorIDs(posts []sqlc.Post) []string {
	seen := make(map[string]bool, len(posts))
	ids := make([]string, 0, len(posts))
	for _, post := range posts {
		if post.Author == "" || seen[post.Author] {
			continue
		}
		seen[post.Author] = true
		ids = append(ids, post.Author)
	}
	return ids
}

// beginRun, endRun and the snapshot helpers keep the live state in one place.
func (h *Handlers) beginRun(origin string, authors []string) {
	h.liveMu.Lock()
	now := time.Now()
	h.running = &runState{Origin: origin, Authors: authors, Round: 1, Since: now, RoundSince: now}
	h.lastError = ""
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

func (h *Handlers) endRun(err error) {
	h.liveMu.Lock()
	h.running = nil
	if err != nil {
		h.lastError = err.Error()
	}
	h.liveMu.Unlock()
	// The run's turn and any summary have landed by now, version or not.
	h.hub.publish(topicBusy | topicTurns)
}

// startRun remembers how to cancel the model call. It returns false when a
// reset has already stopped work, so the caller drops its batch instead of
// starting a turn the reset would have to wait for.
func (h *Handlers) startRun(cancel context.CancelCauseFunc) bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.stopped > 0 {
		return false
	}
	h.cancelRun = cancel
	return true
}

func (h *Handlers) clearRun() {
	h.liveMu.Lock()
	h.cancelRun = nil
	h.liveMu.Unlock()
}

// stopWork cancels the model call in flight and drops the queue, so a reset
// does not wait minutes for a turn it is about to delete. Nothing new starts
// until every reset that called this has resumed.
func (h *Handlers) stopWork(cause error) {
	h.liveMu.Lock()
	h.stopped++
	h.pending = nil
	cancel := h.cancelRun
	h.cancelRun = nil
	h.liveMu.Unlock()
	if cancel != nil {
		cancel(cause)
	}
	h.hub.publish(topicBusy)
}

// errWorldReset, errWorldClosed and errAdminStop are the causes a turn's
// context carries when it is canceled on purpose.
var (
	errWorldReset  = errors.New("the world was reset")
	errWorldClosed = errors.New("the world closed")
	errAdminStop   = errors.New("stopped by admin")
)

// stopTurn cancels the running turn when it is the one the admin looked at.
// A stop that arrives after the turn ended names an old id and does nothing,
// so it cannot cancel the next turn. It never takes h.mu, which the running
// turn holds, and it leaves the queue alone: the posts still get their turn.
func (h *Handlers) stopTurn(turnID int64) bool {
	h.liveMu.Lock()
	cancel := h.cancelRun
	match := h.running != nil && h.running.TurnID == turnID && turnID != 0 &&
		!h.running.Finishing
	h.liveMu.Unlock()
	if !match || cancel == nil {
		return false
	}
	cancel(errAdminStop)
	return true
}

// resumeWork lets the worker run again. A post that arrived during the reset
// is still queued, and its wake was used up, so it gets one now.
func (h *Handlers) resumeWork() {
	h.liveMu.Lock()
	if h.stopped > 0 {
		h.stopped--
	}
	queued := h.stopped == 0 && len(h.pending) > 0
	h.liveMu.Unlock()
	if queued {
		select {
		case h.wake <- struct{}{}:
		default:
		}
	}
}

func (h *Handlers) setRunningRound(round int) {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.Round = round
		h.running.RoundSince = time.Now()
		h.running.Draft = nil
		h.running.RoundDone = false
	}
	h.liveMu.Unlock()
	h.logger.Info("Changeset round started", slog.Int("round", round))
	h.hub.publish(topicBusy)
}

// setFinishing marks the run as past its model calls, so a stop that arrives
// now is refused instead of mislabeling a turn that is already complete.
func (h *Handlers) setFinishing() {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.Finishing = true
	}
	h.liveMu.Unlock()
}

// setRunningTurn names the stored turn this run is writing, and tells the
// turns page. The row exists from here on, so its inspector can show the
// rounds as they finish.
func (h *Handlers) setRunningTurn(id int64) {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.TurnID = id
	}
	h.liveMu.Unlock()
	h.hub.publish(topicTurns)
}

// finishRunningTurn drops the live conversation once it is stored, and tells
// the turns page to read the stored turn. It runs before compaction, so the
// inspector does not wait on the summarizer.
func (h *Handlers) finishRunningTurn() {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.TurnID = 0
		h.running.Messages = nil
		h.running.Draft = nil
		h.running.RoundDone = false
	}
	h.liveMu.Unlock()
	h.hub.publish(topicTurns)
}

// addRunMessage keeps the conversation as it grows: the prompt first, then
// each finished round, which replaces the draft it grew from. The turns page
// shows it in full before the turn is stored.
func (h *Handlers) addRunMessage(message webmaster.Message) {
	var turnID int64
	var messages []webmaster.Message
	h.liveMu.Lock()
	if h.running != nil {
		h.running.Messages = append(h.running.Messages, message)
		if message.Role == "assistant" {
			h.running.Draft = nil
			h.running.RoundDone = true
		}
		turnID, messages = h.running.TurnID, h.running.Messages
	}
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
	// The prompt and each finished round go to the row too, so a turn cut
	// off by a crash or a restart still shows what it read and did. Tool
	// results ride along with the next round or the finish.
	if turnID > 0 && (message.Role == "user" || message.Role == "assistant") {
		h.saveRunningMessages(turnID, messages)
	}
}

// saveRunningMessages writes the conversation so far to a running turn. A
// failed write only costs the admin a view of a crashed turn, so it logs.
func (h *Handlers) saveRunningMessages(turnID int64, messages []webmaster.Message) {
	data, err := json.Marshal(messages)
	if err != nil {
		h.logger.Error("Failed to marshal running messages", slog.Any("error", err))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.queries.SaveRunningMessages(ctx, sqlc.SaveRunningMessagesParams{
		Messages: string(data),
		ID:       turnID,
	}); err != nil {
		h.logger.Warn("Failed to save running messages",
			slog.Int64("turn_id", turnID),
			slog.Any("error", err),
		)
	}
}

// say posts the webmaster's say call on the page while its turn still runs,
// so a visitor hears back before the work is done. It runs under h.mu, inside
// the turn, so a reset cannot delete the room around it.
func (h *Handlers) say(ctx context.Context, text string) error {
	if _, err := h.queries.CreateReply(ctx, text); err != nil {
		return fmt.Errorf("create reply: %w", err)
	}
	h.hub.publish(topicPosts)
	return nil
}

// setDraft keeps the round being written and repaints the admin panel at
// most once per draftEvery. The publish waits out the interval and then
// carries the newest draft, so the last chunk before a pause is never lost.
func (h *Handlers) setDraft(draft webmaster.Draft) {
	h.liveMu.Lock()
	if h.running == nil {
		h.liveMu.Unlock()
		return
	}
	h.running.Draft = &draft
	queue := !h.draftQueued
	h.draftQueued = true
	h.liveMu.Unlock()
	if !queue {
		return
	}
	time.AfterFunc(draftEvery, func() {
		h.liveMu.Lock()
		h.draftQueued = false
		h.liveMu.Unlock()
		h.hub.publish(topicDraft)
	})
}

func (h *Handlers) logRoundDone(stats webmaster.RoundStats) {
	attrs := []any{
		slog.Int("round", stats.Round),
		slog.Int64("ms", stats.Elapsed.Milliseconds()),
		slog.Int64("first_token_ms", stats.FirstToken.Milliseconds()),
		slog.Int64("prompt_tokens", stats.PromptTokens),
		slog.Int64("cached_tokens", stats.CachedTokens),
		slog.Int64("completion_tokens", stats.CompletionTokens),
		slog.Int("reply_runes", stats.ReplyRunes),
		slog.Int("reasoning_runes", stats.ReasoningRunes),
		slog.String("tools", strings.Join(stats.Tools, ",")),
		slog.Int("rejected", stats.Rejected),
		slog.String("finish_reason", stats.FinishReason),
		slog.String("outcomes", strings.Join(stats.Outcomes, " | ")),
	}
	if stats.Deferred != "" {
		attrs = append(attrs, slog.String("done_deferred", stats.Deferred))
	}
	if stats.Resampled {
		attrs = append(attrs, slog.Bool("resampled", true))
	}
	if stats.Stalled {
		attrs = append(attrs, slog.Bool("stalled", true))
	}
	if t := stats.Trace; t != nil {
		attrs = append(attrs,
			slog.String("backend_model", t.Model),
			slog.String("fingerprint", t.Fingerprint),
			slog.Int("attempts", t.Attempts),
			slog.Int64("headers_ms", t.Headers.Milliseconds()),
			slog.Int64("tool_name_ms", t.Name.Milliseconds()),
			slog.Int64("last_event_ms", t.LastEvent.Milliseconds()),
			slog.Int64("longest_gap_ms", t.LongestGap.Milliseconds()),
			slog.String("gap_phase", t.GapPhase),
			slog.Int64("reasoning_tokens", t.ReasoningTokens),
			slog.Bool("finished", t.Finished),
		)
	}
	h.logger.Info("Changeset round finished", attrs...)
}

// setVersion records the current version. A new one is published, so open
// pages restyle or reload. Its schema may declare other keys, so the state
// signals are pushed again too: a stylesheet-only change does not reload.
func (h *Handlers) setVersion(version int64) {
	h.liveMu.Lock()
	changed := h.version != version
	h.version = version
	h.liveMu.Unlock()
	if changed {
		h.hub.publish(topicSite | topicState)
	}
}

// resetLive points the live view at the seed. The queue is left alone: a post
// that landed during the reset is still owed a turn, and stopWork already
// dropped everything older.
func (h *Handlers) resetLive(version int64) {
	h.liveMu.Lock()
	h.version = version
	h.running = nil
	h.lastError = ""
	h.liveMu.Unlock()
	h.hub.publish(topicAll)
}

// hasWork reports a queued post, an admin instruction waiting for the lock,
// or a turn in flight. A world with any of them is not idle.
func (h *Handlers) hasWork() bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return h.running != nil || len(h.pending) > 0 || len(h.waiting) > 0
}

func (h *Handlers) liveSnapshot() (int64, int, *runState, string) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	var running *runState
	if h.running != nil {
		copied := *h.running
		running = &copied
	}
	return h.version, len(h.pending) + len(h.waiting), running, h.lastError
}

// queuedWork copies the posts waiting for the next turn and the admin
// instructions waiting behind the running one, so a page can show them
// without holding the lock while it renders.
func (h *Handlers) queuedWork() ([]sqlc.Post, []waitingInstruction) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return append([]sqlc.Post(nil), h.pending...),
		append([]waitingInstruction(nil), h.waiting...)
}

// runProgress is the live turn for the inspector, or nil when nothing runs.
func (h *Handlers) runProgress() *pages.RunProgress {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.running == nil || h.running.TurnID == 0 {
		return nil
	}
	run := &pages.RunProgress{
		TurnID:     h.running.TurnID,
		Round:      h.running.Round,
		Since:      h.running.Since,
		RoundSince: h.running.RoundSince,
		Authors:    append([]string(nil), h.running.Authors...),
		Messages:   append([]webmaster.Message(nil), h.running.Messages...),
		RoundDone:  h.running.RoundDone,
	}
	if h.running.Draft != nil {
		draft := *h.running.Draft
		run.Draft = &draft
	}
	return run
}

// oldestPendingID is the lowest id among queued posts, or zero.
func (h *Handlers) oldestPendingID() int64 {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	var oldest int64
	for _, post := range h.pending {
		if oldest == 0 || post.ID < oldest {
			oldest = post.ID
		}
	}
	return oldest
}

func (h *Handlers) currentVersion(ctx context.Context) (int64, error) {
	version, _, _, _ := h.liveSnapshot()
	if version > 0 {
		return version, nil
	}
	site, err := h.queries.CurrentSite(ctx)
	if err != nil {
		return 0, err
	}
	h.setVersion(site.ID)
	return site.ID, nil
}

const (
	stateCooldown = 250 * time.Millisecond
	// stateSlotsSweep is how many cooldown entries are kept before the
	// expired ones are swept.
	stateSlotsSweep = 1024
)

// heal copies the seed version forward. It is a restore, not a model call.
// Only the admin panel asks for it; a world left alone keeps its page.
func (h *Handlers) heal(ctx context.Context) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stateMu.Lock()
	defer h.stateMu.Unlock()

	current, err := h.queries.CurrentSite(ctx)
	if err != nil {
		return false, fmt.Errorf("current site: %w", err)
	}
	seed, err := h.queries.SeedSiteVersion(ctx)
	if err != nil {
		return false, fmt.Errorf("seed site: %w", err)
	}
	if sameSiteContent(current, seed) {
		return false, nil
	}

	healed, err := h.carryVersionAfter(
		ctx,
		seed,
		webmaster.TurnHeal,
		"server",
		"the site went quiet; the plain page is back. you remember.",
		func(q *sqlc.Queries) error {
			if err := q.DeleteSharedState(ctx); err != nil {
				return fmt.Errorf("clear shared state: %w", err)
			}
			if err := q.DeleteJournal(ctx); err != nil {
				return fmt.Errorf("clear journal: %w", err)
			}
			return nil
		},
	)
	if err != nil {
		return false, err
	}
	h.setVersion(healed.ID)
	h.hub.publish(topicState | topicJournal)
	h.logger.Info("Site returned to the seed", slog.Int64("version_id", healed.ID))
	return true, nil
}

// allowStateWrite throttles one browser's writes to one key, so a looping
// script is stopped before it touches the database.
func (h *Handlers) allowStateWrite(visitor, key string) bool {
	now := time.Now()
	slot := visitor + "\x00" + key
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if last, ok := h.lastStateAt[slot]; ok && now.Sub(last) < h.stateCooldown {
		return false
	}
	// An entry past its cooldown decides nothing, so a long-running world
	// sweeps them out instead of keeping every browser it ever saw.
	if len(h.lastStateAt) >= stateSlotsSweep {
		for old, at := range h.lastStateAt {
			if now.Sub(at) >= h.stateCooldown {
				delete(h.lastStateAt, old)
			}
		}
	}
	h.lastStateAt[slot] = now
	return true
}

// utcDayStart is the timestamp the "today" changeset count starts from.
func utcDayStart() string {
	return time.Now().UTC().Format("2006-01-02T00:00:00.000Z")
}

// changesetContext detaches the work from the request, so a refresh does not
// cancel a changeset halfway, then bounds it.
func changesetContext(ctx context.Context) (context.Context, context.CancelCauseFunc) {
	return runContext(context.WithoutCancel(ctx))
}

// runContext bounds one turn by changesetTimeout. Its cancel takes a cause, so
// a stop from the admin can be told from a timeout or a reset.
func runContext(parent context.Context) (context.Context, context.CancelCauseFunc) {
	base, cancelCause := context.WithCancelCause(parent)
	ctx, cancelTimeout := context.WithTimeout(base, changesetTimeout)
	return ctx, func(cause error) {
		cancelCause(cause)
		cancelTimeout()
	}
}

func truncate(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
