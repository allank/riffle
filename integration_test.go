//go:build integration

package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// skipIfNoModel skips unless both model env vars are set: loadEmbedder
// needs both, so setting only one would fail confusingly (review T7).
func skipIfNoModel(t *testing.T) {
	t.Helper()
	if os.Getenv("RIFFLE_MODEL_PATH") == "" || os.Getenv("RIFFLE_TOKENIZER_PATH") == "" {
		t.Skip("RIFFLE_MODEL_PATH and RIFFLE_TOKENIZER_PATH not both set; skipping integration test")
	}
}

// runResult is one riffle invocation with stdout not a TTY, so stdout
// carries the JSON envelope and stderr carries any JSON error.
type runResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// envelope decodes a successful run's {"status":"ok","result":{...}}.
func (r runResult) envelope(t *testing.T) map[string]any {
	t.Helper()
	require.Equal(t, 0, r.ExitCode, "stdout: %s\nstderr: %s", r.Stdout, r.Stderr)
	var env struct {
		Status string         `json:"status"`
		Result map[string]any `json:"result"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.Stdout), &env), "stdout is not a JSON envelope: %s", r.Stdout)
	require.Equal(t, "ok", env.Status)
	return env.Result
}

func runRiffle(t *testing.T, bin string, env []string, args ...string) runResult {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else {
		require.NoError(t, err)
	}
	return runResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: code}
}

func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "riffle")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Run())
	return bin
}

func makeTestVault(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dirs := map[string]string{
		"security/oauth2":   "OAuth 2.0 token refresh and PKCE flows",
		"projects/auth":     "Authentication service for the platform",
		"projects/api":      "REST API gateway and middleware",
		"devops/ci":         "Continuous integration pipeline setup",
		"docs/architecture": "System architecture decision records",
	}
	for dir, content := range dirs {
		abs := filepath.Join(root, dir)
		require.NoError(t, os.MkdirAll(abs, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(abs, "notes.md"), []byte(content), 0644))
	}
	// A note at the vault root (review C1: these used to be skipped).
	require.NoError(t, os.WriteFile(filepath.Join(root, "home.md"), []byte("Vault home page"), 0644))
	return root
}

func TestEndToEnd(t *testing.T) {
	skipIfNoModel(t)
	bin := buildBinary(t)
	vault := makeTestVault(t)
	env := os.Environ()
	run := func(args ...string) runResult { return runRiffle(t, bin, env, args...) }

	// 1. Index the vault: 5 notes in subdirectories plus 1 at the root.
	res := run("index", vault).envelope(t)
	assert.Equal(t, vault, res["path"])
	assert.Equal(t, float64(6), res["changed"])
	assert.Equal(t, float64(0), res["skipped"])

	// 2. Query for OAuth content: security/oauth2 must appear.
	res = run("query", "OAuth authentication token", "--index", vault).envelope(t)
	assert.Equal(t, "OAuth authentication token", res["query"])
	assert.Equal(t, vault, res["root"])
	results, ok := res["results"].([]any)
	require.True(t, ok, "results must be an array: %v", res)
	require.NotEmpty(t, results)
	var paths []string
	for _, r := range results {
		paths = append(paths, r.(map[string]any)["path"].(string))
	}
	assert.Contains(t, paths, filepath.Join("security", "oauth2", "notes.md"))

	// 2b. An explicit --format overrides TTY detection (ADR-0005): plain
	// gives one path per line even though stdout is not a terminal, and
	// yaml gives the same envelope as JSON.
	r := run("query", "OAuth authentication token", "--index", vault, "--format", "plain")
	require.Equal(t, 0, r.ExitCode, r.Stderr)
	assert.Contains(t, strings.Split(strings.TrimSpace(r.Stdout), "\n"), filepath.Join("security", "oauth2", "notes.md"))
	r = run("status", "--index", vault, "--format", "yaml")
	require.Equal(t, 0, r.ExitCode, r.Stderr)
	var yamlEnv map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(r.Stdout), &yamlEnv), "stdout: %s", r.Stdout)
	assert.Equal(t, "ok", yamlEnv["status"])
	assert.Equal(t, 6, yamlEnv["result"].(map[string]any)["notes_count"])

	// 3. Status.
	res = run("status", "--index", vault).envelope(t)
	assert.Equal(t, float64(6), res["notes_count"])
	assert.Equal(t, []any{".md"}, res["extensions"])

	// 4. Incremental re-index: nothing changed, every note skipped.
	res = run("index", vault).envelope(t)
	assert.Equal(t, float64(0), res["changed"])
	assert.Equal(t, float64(6), res["skipped"])

	// 5. Modify a file and re-index: the change is picked up.
	require.NoError(t, os.WriteFile(
		filepath.Join(vault, "security/oauth2/notes.md"),
		[]byte("Updated OAuth content with new token exchange patterns"),
		0644,
	))
	res = run("index", vault).envelope(t)
	assert.Equal(t, float64(1), res["changed"])

	// 6. A query with no hits exits 1 with a JSON error on stderr.
	r = run("query", "zzzz qqqq xxxx", "--index", vault, "--threshold", "0.99")
	assert.Equal(t, 1, r.ExitCode)
	assert.Empty(t, r.Stdout)
	var errObj map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.Stderr), &errObj), "stderr: %s", r.Stderr)
	assert.Equal(t, "no_results", errObj["error"])

	// 7. Clean removes .riffle/.
	res = run("clean", "--index", vault).envelope(t)
	assert.Equal(t, true, res["removed"])
	_, statErr := os.Stat(filepath.Join(vault, ".riffle"))
	assert.True(t, os.IsNotExist(statErr), ".riffle must not exist after clean")
}
