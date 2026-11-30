package args

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/cmd/options"
	"github.com/mozilla-ai/mcpd/internal/context"
)

// contextLoader loads the execution context from the path it holds, rather than the configured one.
type contextLoader struct {
	path string
}

// Load returns the execution context stored at the loader's own path.
func (l contextLoader) Load(_ string) (context.Modifier, error) {
	return (&context.DefaultLoader{}).Load(l.path)
}

// readContext returns the stored entries under the keys that hold them, without resolving any name.
func readContext(t *testing.T, path string) map[string]context.ServerExecutionContext {
	t.Helper()

	var cfg context.ExecutionContextConfig
	_, err := toml.DecodeFile(path, &cfg)
	require.NoError(t, err)

	return cfg.Servers
}

// writeContext writes an execution context holding one key that carries surrounding whitespace and one
// that does not, and returns its path.
func writeContext(t *testing.T) string {
	t.Helper()

	return writeContextFile(t, `[servers." github"]
args = ["--padded"]

[servers.github]
args = ["--trimmed"]
`)
}

// writeContextFile writes the given execution context content to a new file and returns its path.
func writeContextFile(t *testing.T, content string) string {
	t.Helper()

	// NOTE: The execution context refuses to save into a directory other users can read.
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "secrets.toml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestCommands_ChangeTheKeyHeldExactly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		newCmd         func(*cmd.BaseCmd, ...options.CmdOption) (*cobra.Command, error)
		args           []string
		wantPaddedArgs []string
	}{
		{
			name:           "clear",
			newCmd:         NewClearCmd,
			args:           []string{" github", "--force"},
			wantPaddedArgs: nil,
		},
		{
			name:           "remove",
			newCmd:         NewRemoveCmd,
			args:           []string{" github", "--", "--padded"},
			wantPaddedArgs: nil,
		},
		{
			name:           "set",
			newCmd:         NewSetCmd,
			args:           []string{" github", "--", "--changed"},
			wantPaddedArgs: []string{"--changed"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeContext(t)

			c, err := tc.newCmd(&cmd.BaseCmd{}, options.WithContextLoader(contextLoader{path: path}))
			require.NoError(t, err)

			var output bytes.Buffer
			c.SetOut(&output)
			c.SetErr(&output)
			c.SetArgs(tc.args)

			require.NoError(t, c.Execute())

			servers := readContext(t, path)

			if tc.wantPaddedArgs == nil {
				require.Empty(t, servers[" github"].RawArgs)
			} else {
				require.Equal(t, tc.wantPaddedArgs, servers[" github"].RawArgs)
			}

			require.Equal(t, []string{"--trimmed"}, servers["github"].RawArgs)
		})
	}
}

func TestCommands_KeepAReferenceTheFileHolds(t *testing.T) {
	t.Setenv("REFERENCED_VALUE", "resolved")

	// NOTE: The execution context refuses to save into a directory other users can read.
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "secrets.toml")
	content := `[servers.github]
args = ["--token=${REFERENCED_VALUE}", "--drop"]
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	c, err := NewRemoveCmd(&cmd.BaseCmd{}, options.WithContextLoader(contextLoader{path: path}))
	require.NoError(t, err)

	var output bytes.Buffer
	c.SetOut(&output)
	c.SetErr(&output)
	c.SetArgs([]string{"github", "--", "--drop"})

	require.NoError(t, c.Execute())

	saved, err := os.ReadFile(path)
	require.NoError(t, err)

	require.NotContains(t, string(saved), "--drop", "the change reaches the file")
	require.Contains(t, string(saved), "${REFERENCED_VALUE}")
	require.NotContains(t, string(saved), "resolved")
}

func TestCommands_ReportTheStoredName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		newCmd func(*cmd.BaseCmd, ...options.CmdOption) (*cobra.Command, error)
		args   []string
	}{
		{
			name:   "clear",
			newCmd: NewClearCmd,
			args:   []string{"github ", "--force"},
		},
		{
			name:   "list",
			newCmd: NewListCmd,
			args:   []string{"github "},
		},
		{
			name:   "remove",
			newCmd: NewRemoveCmd,
			args:   []string{"github ", "--", "--trimmed"},
		},
		{
			name:   "set",
			newCmd: NewSetCmd,
			args:   []string{"github ", "--", "--changed"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeContext(t)

			c, err := tc.newCmd(&cmd.BaseCmd{}, options.WithContextLoader(contextLoader{path: path}))
			require.NoError(t, err)

			var output bytes.Buffer
			c.SetOut(&output)
			c.SetErr(&output)
			c.SetArgs(tc.args)

			require.NoError(t, c.Execute())

			// NOTE: The supplied name keeps a trailing space the stored key does not, so a report of the
			// supplied name reads as a key no entry holds.
			require.Contains(t, output.String(), "'github'")
			require.NotContains(t, output.String(), "'github '")
		})
	}
}

func TestListCmd_ReportsTheKeyHeldExactly(t *testing.T) {
	t.Parallel()

	path := writeContext(t)

	c, err := NewListCmd(&cmd.BaseCmd{}, options.WithContextLoader(contextLoader{path: path}))
	require.NoError(t, err)

	var output bytes.Buffer
	c.SetOut(&output)
	c.SetErr(&output)
	c.SetArgs([]string{" github"})

	require.NoError(t, c.Execute())
	require.Contains(t, output.String(), "--padded")
	require.NotContains(t, output.String(), "--trimmed")
}

func TestListCmd_ReportsTheTextTheFileHolds(t *testing.T) {
	t.Setenv("REFERENCED_VALUE", "resolved")

	// NOTE: The execution context refuses to save into a directory other users can read.
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "secrets.toml")
	content := `[servers.github]
args = ["--token=${REFERENCED_VALUE}"]
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	c, err := NewListCmd(&cmd.BaseCmd{}, options.WithContextLoader(contextLoader{path: path}))
	require.NoError(t, err)

	var output bytes.Buffer
	c.SetOut(&output)
	c.SetErr(&output)
	c.SetArgs([]string{"github"})

	require.NoError(t, c.Execute())
	require.Contains(t, output.String(), "${REFERENCED_VALUE}")
	require.NotContains(t, output.String(), "resolved")
}

func TestCommands_ReportNoChangeWhenNothingChanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		newCmd  func(*cmd.BaseCmd, ...options.CmdOption) (*cobra.Command, error)
		args    []string
	}{
		{
			name:    "clear",
			content: "[servers.github.env]\nTOKEN = \"kept\"\n",
			newCmd:  NewClearCmd,
			args:    []string{"github", "--force"},
		},
		{
			name:    "remove",
			content: "[servers.github]\nargs = [\"--kept\"]\n",
			newCmd:  NewRemoveCmd,
			args:    []string{"github", "--", "--absent"},
		},
		{
			name:    "set",
			content: "[servers.github]\nargs = [\"--kept\"]\n",
			newCmd:  NewSetCmd,
			args:    []string{"github", "--", "--kept"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeContextFile(t, tc.content)

			c, err := tc.newCmd(&cmd.BaseCmd{}, options.WithContextLoader(contextLoader{path: path}))
			require.NoError(t, err)

			var output bytes.Buffer
			c.SetOut(&output)
			c.SetErr(&output)
			c.SetArgs(tc.args)

			require.NoError(t, c.Execute())
			require.Contains(t, output.String(), "No changes")
			require.NotContains(t, output.String(), "✓")
		})
	}
}
