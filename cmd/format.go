package cmd

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// Output formats accepted by --format. See docs/adr/0005-cli-output-contract.md.
const (
	formatPlain = "plain"
	formatJSON  = "json"
	formatYAML  = "yaml"
)

const formatFlagHelp = "Output format: plain, json or yaml. Overrides terminal detection " +
	"(default: human text on a terminal, the JSON envelope otherwise)"

// addFormatFlag registers --format on a command whose result goes
// through emit.
func addFormatFlag(c *cobra.Command) {
	c.Flags().String("format", "", formatFlagHelp)
}

// validateFormat rejects an unknown --format value before any work runs.
// For json and yaml it also turns on murli's agent mode, so errors are
// JSON on stderr even on a terminal: a caller that asked for structured
// output gets structured errors too.
func validateFormat(c *cobra.Command) error {
	f := c.Flags().Lookup("format")
	if f == nil {
		return nil
	}
	switch f.Value.String() {
	case "", formatPlain:
		return nil
	case formatJSON, formatYAML:
		if c.Flags().Lookup("agent") != nil {
			_ = c.Flags().Set("agent", "true")
		}
		return nil
	default:
		return &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "invalid_argument",
			Message:     fmt.Sprintf("unknown --format %q", f.Value.String()),
			Suggestion:  "Use --format plain, json or yaml, or omit it.",
			Recoverable: true,
		}
	}
}

// emit writes a command's successful result in the mode ADR-0005 picks:
//
//   - --format plain: human writes the human text, whatever stdout is.
//   - --format json: the murli envelope {"status":"ok","result":payload}.
//   - --format yaml: the same envelope, encoded as YAML.
//   - no --format: human text when stdout is a terminal (and --agent is
//     not set), otherwise the JSON envelope.
func emit(c *cobra.Command, human func(w io.Writer), payload any) error {
	out := c.OutOrStdout()
	format, _ := c.Flags().GetString("format")
	switch format {
	case formatPlain:
		human(out)
		return nil
	case formatJSON:
		murli.NewWriter(out, c.ErrOrStderr(), true).WriteSuccess("", payload)
		return nil
	case formatYAML:
		return writeYAMLEnvelope(out, payload)
	}
	w := murlicobra.NewWriter(c)
	if w.IsTTY() {
		human(out)
		return nil
	}
	w.WriteSuccess("", payload)
	return nil
}

// writeYAMLEnvelope encodes the murli envelope as YAML. The payload goes
// through JSON first so YAML uses exactly the JSON field names (the
// payload types carry json tags, not yaml tags).
func writeYAMLEnvelope(w io.Writer, payload any) error {
	raw, err := json.Marshal(map[string]any{"status": "ok", "result": payload})
	if err != nil {
		return err
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return err
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(generic); err != nil {
		return err
	}
	return enc.Close()
}
