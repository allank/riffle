package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type fakePayload struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}

// runEmit runs emit on a throwaway command whose stdout is a buffer, so
// stdout is never a TTY: the same position as an agent or a pipe.
func runEmit(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := &cobra.Command{
		Use:     "fake",
		PreRunE: func(c *cobra.Command, _ []string) error { return validateFormat(c) },
		RunE: func(c *cobra.Command, _ []string) error {
			return emit(c, func(w io.Writer) { fmt.Fprintln(w, "notes/a.md") }, fakePayload{Path: "notes/a.md", Count: 2})
		},
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	addFormatFlag(c)
	c.Flags().Bool("agent", false, "")
	c.SetOut(&out)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), err
}

func decodeEnvelope(t *testing.T, s string) map[string]any {
	t.Helper()
	var env map[string]any
	require.NoError(t, json.Unmarshal([]byte(s), &env), "not JSON: %s", s)
	return env
}

// ADR-0005: with no --format, a non-TTY caller gets the murli envelope.
func TestEmitDefaultNonTTYIsJSONEnvelope(t *testing.T) {
	out, err := runEmit(t)
	require.NoError(t, err)
	env := decodeEnvelope(t, out)
	assert.Equal(t, "ok", env["status"])
	assert.Equal(t, map[string]any{"path": "notes/a.md", "count": float64(2)}, env["result"])
}

// ADR-0005: an explicit --format overrides TTY detection.
func TestEmitFormatPlainOverridesTTYDetection(t *testing.T) {
	out, err := runEmit(t, "--format", "plain")
	require.NoError(t, err)
	assert.Equal(t, "notes/a.md\n", out)
}

func TestEmitFormatJSONIsEnvelope(t *testing.T) {
	out, err := runEmit(t, "--format", "json")
	require.NoError(t, err)
	assert.Equal(t, "ok", decodeEnvelope(t, out)["status"])
}

// YAML carries the same envelope and the same field names as JSON.
func TestEmitFormatYAMLIsSameEnvelope(t *testing.T) {
	out, err := runEmit(t, "--format", "yaml")
	require.NoError(t, err)
	var env map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(out), &env), "not YAML: %s", out)
	assert.Equal(t, "ok", env["status"])
	assert.Equal(t, map[string]any{"path": "notes/a.md", "count": 2}, env["result"])
}

func TestEmitRejectsUnknownFormat(t *testing.T) {
	_, err := runEmit(t, "--format", "xml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "xml")
}
