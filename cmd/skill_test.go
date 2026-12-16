package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/allank/murli"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/allank/riffle/skills"
)

const skillSource = "../skills/riffle/SKILL.md"

// runSkillCmd runs a fresh `riffle skill` with stdout in a buffer.
func runSkillCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := newSkillCmd()
	c.PreRunE = func(c *cobra.Command, _ []string) error { return validateFormat(c) }
	c.Flags().Bool("agent", false, "")
	c.SilenceErrors, c.SilenceUsage = true, true
	c.SetOut(&out)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), err
}

func TestSkill_EmbeddedMatchesSource(t *testing.T) {
	src, err := os.ReadFile(skillSource)
	require.NoError(t, err)
	assert.Equal(t, string(src), string(skills.Riffle), "embedded skill is stale: rebuild")
}

func TestSkill_PrintPlainIsRawMarkdown(t *testing.T) {
	out, err := runSkillCmd(t, "--format", "plain")
	require.NoError(t, err)
	assert.Equal(t, string(skills.Riffle), out)
}

func TestSkill_PrintJSONEnvelope(t *testing.T) {
	out, err := runSkillCmd(t, "--format", "json")
	require.NoError(t, err)
	env := decodeEnvelope(t, out)
	assert.Equal(t, "ok", env["status"])
	result := env["result"].(map[string]any)
	assert.Equal(t, "riffle", result["name"])
	assert.Equal(t, string(skills.Riffle), result["content"])
}

func installResult(t *testing.T, out string) skillInstallPayload {
	t.Helper()
	var env struct {
		Result skillInstallPayload `json:"result"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	return env.Result
}

func TestSkill_InstallWritesRefusesAndForces(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "riffle", "SKILL.md")

	out, err := runSkillCmd(t, "--install", dir, "--format", "json")
	require.NoError(t, err)
	assert.Equal(t, skillInstallPayload{Path: target, Action: "created"}, installResult(t, out))
	got, _ := os.ReadFile(target)
	assert.Equal(t, skills.Riffle, got)

	out, err = runSkillCmd(t, "--install", dir, "--format", "json")
	require.NoError(t, err, "same content must not need --force")
	assert.Equal(t, "unchanged", installResult(t, out).Action)

	require.NoError(t, os.WriteFile(target, []byte("hand edited\n"), 0o644))
	_, err = runSkillCmd(t, "--install", dir, "--format", "json")
	var agentErr *murli.AgentError
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, "file_exists", agentErr.ErrorType)
	assert.Equal(t, murli.ExitUserError, agentErr.Code)
	got, _ = os.ReadFile(target)
	assert.Equal(t, "hand edited\n", string(got), "refused install must leave the file alone")

	out, err = runSkillCmd(t, "--install", dir, "--force", "--format", "json")
	require.NoError(t, err)
	assert.Equal(t, "replaced", installResult(t, out).Action)
	got, _ = os.ReadFile(target)
	assert.Equal(t, skills.Riffle, got)
}

func TestSkill_ForceWithoutInstallIsInvalid(t *testing.T) {
	_, err := runSkillCmd(t, "--force")
	var agentErr *murli.AgentError
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, "invalid_argument", agentErr.ErrorType)
}

// Every --flag the skill names must exist on some riffle command, so the
// skill cannot drift from the CLI.
func TestSkill_NamesOnlyRealFlags(t *testing.T) {
	// Added to the root by murlicobra.Enable at Execute time.
	known := map[string]bool{"agent": true, "schema": true}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		c.Flags().VisitAll(func(f *pflag.Flag) { known[f.Name] = true })
		c.PersistentFlags().VisitAll(func(f *pflag.Flag) { known[f.Name] = true })
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)

	for _, m := range regexp.MustCompile(`--([a-z][a-z-]*)`).FindAllStringSubmatch(string(skills.Riffle), -1) {
		assert.True(t, known[m[1]], "SKILL.md names --%s, which no riffle command has", m[1])
	}
}
