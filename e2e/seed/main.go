// Command seed prepares a fresh registry and one world for task e2e.
//
// It runs before the app starts: it opens a new registry with the real
// migrations, bootstraps the admin password, creates two password visitors,
// registers one world, and mints a local admin API token for the publish route.
// With WORLD_DB set, it copies that world file into the run instead of creating
// an empty one, so the run starts from real journal rows, posts, versions and
// state. The credentials it writes are temporary and owner-only; run.mjs
// deletes them when the run ends.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/worlds"
)

// visitor is one password account the gate signs in with.
type visitor struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Display  string `json:"display"`
}

func main() {
	registryPath := mustEnv("REGISTRY_PATH")
	worldsDir := mustEnv("WORLDS_DIR")
	adminPassword := mustEnv("ADMIN_PASSWORD")
	slug := mustEnv("WORLD_SLUG")
	accountsPath := mustEnv("ACCOUNTS_PATH")
	tokenPath := mustEnv("ADMIN_TOKEN_PATH")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	reg, err := registry.Open(ctx, registryPath, beaverdream.RegistryMigrationsFS, logger)
	if err != nil {
		fatal("open registry: %v", err)
	}
	defer func() { _ = reg.Close() }()

	if _, err := reg.EnsureSystemAdmin(ctx, adminPassword); err != nil {
		fatal("bootstrap admin: %v", err)
	}

	visitors := []visitor{
		{Username: "gate1", Password: "gatepass1", Display: "Gate Visitor 1"},
		{Username: "gate2", Password: "gatepass2", Display: "Gate Visitor 2"},
	}
	for _, v := range visitors {
		if _, err := reg.CreateIdentityWithPassword(
			ctx, v.Username, v.Password, v.Display,
		); err != nil {
			fatal("create %s: %v", v.Username, err)
		}
	}

	manager := worlds.NewManager(reg, worldsDir, beaverdream.WorldMigrationsFS, logger)
	var world *registry.World
	if worldDB := strings.TrimSpace(os.Getenv("WORLD_DB")); worldDB != "" {
		world, err = importWorld(ctx, reg, manager, worldDB, slug)
	} else {
		world, err = manager.Create(ctx, registry.SystemAdminID, slug)
	}
	if err != nil {
		fatal("create world %q: %v", slug, err)
	}

	identity, session, _, err := reg.Login(ctx, registry.SystemAdminUsername, adminPassword)
	if err != nil {
		fatal("sign in as admin: %v", err)
	}
	_, token, err := reg.CreateAPIToken(ctx, identity.ID, session.LoginID, session.Hash)
	if err != nil {
		fatal("mint admin token: %v", err)
	}

	if err := writeJSON(accountsPath, visitors); err != nil {
		fatal("write accounts: %v", err)
	}
	if err := writeFile(tokenPath, token); err != nil {
		fatal("write admin token: %v", err)
	}

	fmt.Printf("world %s (%s): %d visitor accounts, admin token written\n",
		world.Slug, world.ID, len(visitors))
}

// importWorld registers a copied world file under its own id and opens it once,
// so the migrations run exactly as they do when the app loads it. The file name
// is the immutable world id a copied registry row uses.
func importWorld(
	ctx context.Context,
	reg *registry.Registry,
	manager *worlds.Manager,
	src, slug string,
) (*registry.World, error) {
	if err := worlds.ValidateSlug(slug); err != nil {
		return nil, err
	}
	id := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	if err := worlds.ValidateSlug(id); err != nil {
		return nil, fmt.Errorf("world file %s: %w", src, err)
	}
	if _, err := reg.CreateWorldRecord(ctx, id, slug, registry.SystemAdminID); err != nil {
		return nil, err
	}
	if err := copyFile(src, manager.Path(id)); err != nil {
		return nil, fmt.Errorf("copy world file: %w", err)
	}
	if err := reg.SetWorldStatus(ctx, id, registry.WorldReady); err != nil {
		return nil, err
	}
	handle, err := manager.Open(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("open copied world: %w", err)
	}
	defer func() { _ = handle.Close() }()
	return &handle.Info, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func writeJSON(path string, value any) error {
	buf, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, string(append(buf, '\n')))
}

// writeFile keeps credentials off other accounts: the folder is 0700 and the
// file is 0600.
func writeFile(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o600)
}

func mustEnv(name string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		fatal("%s is required", name)
	}
	return value
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
