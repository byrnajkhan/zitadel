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

	"github.com/spf13/viper"

	"github.com/zitadel/zitadel/cmd"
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

	// 2. Configure ZITADEL
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(cmd.DefaultConfig())); err != nil {
		t.Fatalf("failed to read default config: %v", err)
	}

	// Load integration-specific overrides
	repoRoot := findRepoRoot(t)
	integrationConfig := filepath.Join(repoRoot, "apps", "api", "test-integration-api.yaml")
	v.SetConfigFile(integrationConfig)
	if err := v.MergeInConfig(); err != nil {
		t.Fatalf("failed to merge integration config: %v", err)
	}

	// Override database connection to point to testcontainer
	v.Set("Database.Postgres.Host", pg.Host)
	v.Set("Database.Postgres.Port", pg.Port)
	v.Set("Database.Postgres.User.Username", "zitadel")
	v.Set("Database.Postgres.User.Password", "zitadel")
	v.Set("Database.Postgres.User.SSL.Mode", "disable")
	v.Set("Database.Postgres.Admin.Username", "zitadel")
	v.Set("Database.Postgres.Admin.Password", "zitadel")
	v.Set("Database.Postgres.Admin.SSL.Mode", "disable")

	// Override Redis to point to testcontainer
	v.Set("Caches.Connectors.Redis.Addr", redis.Addr)

	// Create PAT output directory
	patDir := filepath.Join(repoRoot, ".artifacts", "api-test-integration")
	if err := os.MkdirAll(patDir, 0o755); err != nil {
		t.Fatalf("failed to create PAT directory: %v", err)
	}

	config := new(start.Config)
	if err := v.Unmarshal(config); err != nil {
		t.Fatalf("failed to unmarshal config: %v", err)
	}

	// 3. Start ZITADEL in-process
	serverCh := make(chan *start.Server, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- start.StartZitadel(ctx, config, "MasterkeyNeedsToHave32Characters", serverCh)
	}()

	// Wait for server or error
	select {
	case server := <-serverCh:
		t.Logf("ZITADEL started, listening on port %d", server.Config.Port)
	case err := <-errCh:
		t.Fatalf("ZITADEL failed to start: %v", err)
	case <-time.After(5 * time.Minute):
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
	cancel()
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
