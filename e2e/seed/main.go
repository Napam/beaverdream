// Command seed prepares a fresh registry and one empty world for task e2e.
//
// It runs before the app starts: it opens a new registry with the real
// migrations, bootstraps the admin password, creates two password visitors,
// creates one world, and mints a local admin API token for the publish route.
// The credentials it writes are temporary and owner-only; run.mjs deletes them
// when the run ends.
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
	world, err := manager.Create(ctx, registry.SystemAdminID, slug)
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
