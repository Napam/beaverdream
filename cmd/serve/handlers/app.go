package handlers

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/lib/worlds"
)

// AppConfig is the instance-wide wiring. Config is copied into every world.
type AppConfig struct {
	Config           Config
	Budget           registry.Budget
	ModelConcurrency int
	WorldIdleTimeout time.Duration
}

// App owns the registry, the open worlds and the two planes. One App serves the
// app port and the play port from the same process.
type App struct {
	logger    *slog.Logger
	reg       *registry.Registry
	worlds    *worlds.Manager
	newRunner func() *webmaster.ChangesetRunner
	cfg       AppConfig
	sem       chan struct{}

	mu       sync.Mutex
	runtimes map[string]*worldRuntime
	loading  map[string]*worldLoad
	deleting map[string]bool
	closed   bool
	stop     chan struct{}
	wg       sync.WaitGroup
}

// NewApp wires the instance. The world files are not opened until a request
// needs one.
func NewApp(
	logger *slog.Logger,
	reg *registry.Registry,
	manager *worlds.Manager,
	newRunner func() *webmaster.ChangesetRunner,
	cfg AppConfig,
) *App {
	app := &App{
		logger:    logger,
		reg:       reg,
		worlds:    manager,
		newRunner: newRunner,
		cfg:       cfg,
		runtimes:  make(map[string]*worldRuntime),
		loading:   make(map[string]*worldLoad),
		deleting:  make(map[string]bool),
		stop:      make(chan struct{}),
	}
	if cfg.ModelConcurrency > 0 {
		app.sem = make(chan struct{}, cfg.ModelConcurrency)
	}
	if cfg.WorldIdleTimeout > 0 {
		app.wg.Add(1)
		go app.reapIdle()
	}
	return app
}

// Close stops every world worker and closes every handle.
func (a *App) Close() {
	a.mu.Lock()
	a.closed = true
	loads := make([]<-chan struct{}, 0, len(a.loading))
	for _, load := range a.loading {
		loads = append(loads, load.ready)
	}
	a.mu.Unlock()
	close(a.stop)
	a.wg.Wait()
	for _, ready := range loads {
		<-ready
	}

	a.mu.Lock()
	ids := make([]string, 0, len(a.runtimes))
	for id := range a.runtimes {
		ids = append(ids, id)
	}
	a.mu.Unlock()
	for _, id := range ids {
		a.evict(context.Background(), id)
	}
}
