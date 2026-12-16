package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/allank/riffle/skills"
)

// The agent skill is embedded in the binary so the installed copy always
// matches the installed version (ADR-0006).

func init() {
	rootCmd.AddCommand(newSkillCmd())
}

func newSkillCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "skill",
		Short: "Print or install the Riffle agent skill (SKILL.md)",
		Args:  cobra.NoArgs,
		RunE:  runSkill,
	}
	c.Flags().String("install", "", "Write the skill to <dir>/riffle/SKILL.md instead of printing it")
	c.Flags().Bool("force", false, "With --install, replace an existing SKILL.md that differs from this version's")
	addFormatFlag(c)

	murlicobra.Annotate(c, murli.Metadata{
		AgentDescription: "Prints the agent skill (SKILL.md) that matches this riffle binary, or installs it into a skills directory.",
		WhenToUse:        "Use to read how an agent should use Riffle, or to install that guidance into an agent's skills directory (for example ~/.claude/skills).",
		Idempotent:       true,
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "The murli envelope {\"status\":\"ok\",\"result\":{...}}. Without --install the result is {name, version, content}; with --install it is {path, action}. --install refuses to replace a different file without --force (exit 1, error file_exists). --format plain prints the raw Markdown.",
			Shape: map[string]any{
				"name":    "string (skill name, without --install)",
				"version": "string (riffle version the skill ships with, without --install)",
				"content": "string (the SKILL.md Markdown, without --install)",
				"path":    "string (absolute path written, with --install)",
				"action":  "string (with --install: created, replaced or unchanged)",
			},
		},
		Examples: []string{
			"riffle skill --format plain",
			"riffle skill --install ~/.claude/skills",
			"riffle skill --install ~/.claude/skills --force",
		},
	})
	return c
}

// skillPayload is the result of `riffle skill` without --install.
type skillPayload struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Content string `json:"content"`
}

// skillInstallPayload is the result of `riffle skill --install`.
type skillInstallPayload struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

func runSkill(cmd *cobra.Command, _ []string) error {
	force, _ := cmd.Flags().GetBool("force")
	if !cmd.Flags().Changed("install") {
		if force {
			return invalidArgument("--force only applies with --install", "Add --install <dir>, or drop --force.")
		}
		human := func(w io.Writer) { _, _ = w.Write(skills.Riffle) }
		return emit(cmd, human, skillPayload{Name: "riffle", Version: Version, Content: string(skills.Riffle)})
	}

	dir, _ := cmd.Flags().GetString("install")
	if dir == "" {
		return invalidArgument("--install needs a directory", "Pass the skills directory, e.g. --install ~/.claude/skills.")
	}
	path, err := filepath.Abs(filepath.Join(dir, "riffle", "SKILL.md"))
	if err != nil {
		return err
	}
	action, err := installSkill(path, skills.Riffle, force)
	if err != nil {
		return err
	}
	human := func(w io.Writer) { fmt.Fprintf(w, "%s %s\n", action, path) }
	return emit(cmd, human, skillInstallPayload{Path: path, Action: action})
}

// installSkill writes content to path and reports what it did: created,
// replaced or unchanged. A different existing file is kept unless force
// is set.
func installSkill(path string, content []byte, force bool) (string, error) {
	action := "created"
	existing, err := os.ReadFile(path)
	switch {
	case err == nil && bytes.Equal(existing, content):
		return "unchanged", nil
	case err == nil && !force:
		return "", &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "file_exists",
			Message:     fmt.Sprintf("%s exists and differs from this version's skill", path),
			Suggestion:  "Re-run with --force to replace it, or compare it with `riffle skill --format plain` first.",
			Recoverable: true,
		}
	case err == nil:
		action = "replaced"
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return "", err
	}
	return action, nil
}

func invalidArgument(msg, suggestion string) error {
	return &murli.AgentError{
		Code:        murli.ExitUserError,
		ErrorType:   "invalid_argument",
		Message:     msg,
		Suggestion:  suggestion,
		Recoverable: true,
	}
}
