//go:build integration

// Package integration_test provides an orchestrator that starts all infrastructure
// (Postgres, Redis) via testcontainers-go, boots ZITADEL in-process, and then
// runs all integration test packages.
package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/zitadel/zitadel/cmd"
	"github.com/zitadel/zitadel/cmd/initialise"
	"github.com/zitadel/zitadel/cmd/setup"
	"github.com/zitadel/zitadel/cmd/start"
	"github.com/zitadel/zitadel/internal/integration"
)

// TestIntegration is the single orchestrator entry point.
// It starts testcontainers for Postgres and Redis, boots ZITADEL in-process,
// then discovers and runs all integration_test packages under internal/.
func TestIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration tests in short mode")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// 1. Start infrastructure via testcontainers
	t.Log("Starting Postgres testcontainer...")
	pg, pgCleanup := integration.StartPostgres(ctx)
	t.Cleanup(pgCleanup)
	t.Logf("Postgres ready at %s", pg.ConnStr)

	t.Log("Starting Redis testcontainer...")
	redis, redisCleanup := integration.StartRedis(ctx)
	t.Cleanup(redisCleanup)
	t.Logf("Redis ready at %s", redis.Addr)

	// 2. Configure ZITADEL via the global viper instance (required by NewConfig)
	viper.Reset()
	viper.AutomaticEnv()
	viper.SetEnvPrefix("ZITADEL")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.SetConfigType("yaml")

	if err := viper.ReadConfig(bytes.NewReader(cmd.DefaultConfig())); err != nil {
		t.Fatalf("failed to read default config: %v", err)
	}

	// Load integration-specific overrides
	repoRoot := findRepoRoot(t)
	integrationConfig := filepath.Join(repoRoot, "apps", "api", "test-integration-api.yaml")
	viper.SetConfigFile(integrationConfig)
	if err := viper.MergeInConfig(); err != nil {
		t.Fatalf("failed to merge integration config: %v", err)
	}

	// Override infrastructure config via env vars.
	// Env vars propagate to all viper instances (setup, start, child processes)
	// while viper.Set() only affects the global viper instance.
	t.Setenv("ZITADEL_DATABASE_POSTGRES_HOST", pg.Host)
	t.Setenv("ZITADEL_DATABASE_POSTGRES_PORT", pg.Port)
	t.Setenv("ZITADEL_DATABASE_POSTGRES_USER_USERNAME", "zitadel")
	t.Setenv("ZITADEL_DATABASE_POSTGRES_USER_PASSWORD", "zitadel")
	t.Setenv("ZITADEL_DATABASE_POSTGRES_USER_SSL_MODE", "disable")
	t.Setenv("ZITADEL_DATABASE_POSTGRES_ADMIN_USERNAME", "zitadel")
	t.Setenv("ZITADEL_DATABASE_POSTGRES_ADMIN_PASSWORD", "zitadel")
	t.Setenv("ZITADEL_DATABASE_POSTGRES_ADMIN_SSL_MODE", "disable")
	t.Setenv("ZITADEL_CACHES_CONNECTORS_REDIS_ENABLED", "true")
	t.Setenv("ZITADEL_CACHES_CONNECTORS_REDIS_ADDR", redis.Addr)
	t.Setenv("ZITADEL_PORT", "8082")
	t.Setenv("ZITADEL_EXTERNALPORT", "8082")

	// Create PAT output directory
	patDir := filepath.Join(repoRoot, ".artifacts", "api-test-integration")
	if err := os.MkdirAll(patDir, 0o755); err != nil {
		t.Fatalf("failed to create PAT directory: %v", err)
	}

	// Create a minimal cobra command to satisfy NewConfig signatures.
	// NewConfig only uses cmd.Context() and cmd.SetContext().
	cobraCmd := &cobra.Command{}
	cobraCmd.SetContext(ctx)
	masterKey := "MasterkeyNeedsToHave32Characters"

	// Phase 1: Initialise (create DB schema, users, grants)
	t.Log("Running initialise phase...")
	initConfig, initShutdown, err := initialise.NewConfig(cobraCmd, viper.GetViper())
	if err != nil {
		t.Fatalf("init config: %v", err)
	}
	if err = initialise.InitAll(cobraCmd.Context(), initConfig); err != nil {
		t.Fatalf("init all: %v", err)
	}
	_ = initShutdown(cobraCmd.Context())

	// Phase 2: Setup (run migrations, create first instance)
	t.Log("Running setup phase...")
	setupConfig, setupShutdown, err := setup.NewConfig(cobraCmd, viper.GetViper())
	if err != nil {
		t.Fatalf("setup config: %v", err)
	}
	setupSteps, err := setup.NewSteps(cobraCmd.Context(), viper.New())
	if err != nil {
		t.Fatalf("setup steps: %v", err)
	}
	if err = setup.Setup(cobraCmd.Context(), setupConfig, setupSteps, masterKey); err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = setupShutdown(cobraCmd.Context())

	// Phase 3: Start ZITADEL in-process
	t.Log("Starting ZITADEL...")
	startConfig, startShutdown, err := start.NewConfig(cobraCmd, viper.GetViper())
	if err != nil {
		t.Fatalf("start config: %v", err)
	}

	serverCh := make(chan *start.Server, 1)
	errCh := make(chan error, 1)
	serverCtx, serverCancel := context.WithCancel(cobraCmd.Context())
	go func() {
		err := start.StartZitadel(serverCtx, startConfig, masterKey, serverCh)
		_ = startShutdown(serverCtx)
		errCh <- err
	}()

	// Wait for server or error
	select {
	case server := <-serverCh:
		t.Logf("ZITADEL started, listening on port %d", server.Config.Port)
	case err := <-errCh:
		serverCancel()
		t.Fatalf("ZITADEL failed to start: %v", err)
	case <-time.After(5 * time.Minute):
		serverCancel()
		t.Fatal("ZITADEL startup timed out")
	}

	// 4. Discover and run integration test packages
	packages := discoverIntegrationPackages(t, repoRoot)
	if len(packages) == 0 {
		t.Fatal("no integration test packages found")
	}
	t.Logf("Found %d integration test packages", len(packages))

	// Run tests via go test subprocess
	args := []string{"test",
		"-tags", "integration",
		"-timeout", "60m",
		"-count", "1",
		"-p", "4",
		"-v",
	}
	args = append(args, packages...)

	goTest := exec.CommandContext(ctx, "go", args...)
	goTest.Dir = repoRoot
	goTest.Stdout = os.Stdout
	goTest.Stderr = os.Stderr
	goTest.Env = append(os.Environ(),
		"INTEGRATION_TESTCONTAINERS=true",
	)

	if err := goTest.Run(); err != nil {
		t.Fatalf("integration tests failed: %v", err)
	}

	// 5. Shutdown
	serverCancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Logf("ZITADEL shutdown: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Log("ZITADEL shutdown timed out")
	}
}

// findRepoRoot returns the absolute path to the git repository root.
func findRepoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("failed to find repo root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// discoverIntegrationPackages finds all Go packages that contain
// files with the "integration" build tag.
func discoverIntegrationPackages(t *testing.T, repoRoot string) []string {
	t.Helper()

	// Find all directories containing files with //go:build integration
	cmd := exec.Command("grep", "-rl", "--include=*.go", "//go:build integration", "internal/")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		// grep returns exit 1 if no matches
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return nil
		}
		t.Fatalf("failed to discover integration packages: %v", err)
	}

	// Extract unique directory paths and convert to Go import paths
	seen := make(map[string]bool)
	var packages []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		dir := filepath.Dir(line)
		pkg := fmt.Sprintf("./%s/...", dir)
		// Deduplicate at directory level
		if !seen[dir] {
			seen[dir] = true
			packages = append(packages, pkg)
		}
	}
	return packages
}
