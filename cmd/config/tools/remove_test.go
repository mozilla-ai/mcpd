package tools

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	cmdopts "github.com/mozilla-ai/mcpd/internal/cmd/options"
	"github.com/mozilla-ai/mcpd/internal/config"
)

type mockConfigForRemove struct {
	servers   []config.ServerEntry
	addErr    error
	removeErr error
	updateErr error
}

func (m *mockConfigForRemove) AddServer(entry config.ServerEntry) error {
	if m.addErr != nil {
		return m.addErr
	}
	m.servers = append(m.servers, entry)
	return nil
}

func (m *mockConfigForRemove) RemoveServer(name string) error {
	if m.removeErr != nil {
		return m.removeErr
	}
	for i, s := range m.servers {
		if s.Name == name {
			m.servers = append(m.servers[:i], m.servers[i+1:]...)
			return nil
		}
	}
	return nil
}

// UpdateServer replaces the entry it resolves and reports a name it does not hold, as the real config
// does.
func (m *mockConfigForRemove) UpdateServer(entry config.ServerEntry) error {
	if m.updateErr != nil {
		return m.updateErr
	}

	for i, s := range m.servers {
		if s.Name == entry.Name {
			m.servers[i] = entry

			return nil
		}
	}

	return fmt.Errorf("server '%s' not found in config", entry.Name)
}

func (m *mockConfigForRemove) ListServers() []config.ServerEntry {
	return m.servers
}

func (m *mockConfigForRemove) SaveConfig() error {
	return nil
}

type mockLoaderForRemove struct {
	cfg *mockConfigForRemove
	err error
}

func (m *mockLoaderForRemove) Load(_ string) (config.Modifier, error) {
	return m.cfg, m.err
}

func TestRemoveCmd_MatchesAServerNameWithoutRegardToCase(t *testing.T) {
	t.Parallel()

	cfg := &mockConfigForRemove{
		servers: []config.ServerEntry{
			{
				Name:  "test-server",
				Tools: []string{"tool1", "tool2"},
			},
		},
	}

	removeCmd, err := NewRemoveCmd(&cmd.BaseCmd{}, cmdopts.WithConfigLoader(&mockLoaderForRemove{cfg: cfg}))
	require.NoError(t, err)

	var out bytes.Buffer
	removeCmd.SetOut(&out)
	removeCmd.SetErr(&out)

	err = removeCmd.RunE(removeCmd, []string{"Test-Server", "tool1"})
	require.NoError(t, err)

	// The entry the lookup found is the entry rewritten, so the server is not duplicated.
	require.Len(t, cfg.servers, 1)
	require.Equal(t, "test-server", cfg.servers[0].Name)
	require.Equal(t, []string{"tool2"}, cfg.servers[0].Tools)
	require.Contains(t, out.String(), "✓ Tools removed for server 'test-server'")
}

func TestRemoveCmd_RemoveAllTools(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		serverName    string
		initialTools  []string
		toolsToRemove []string
		expectedError string
	}{
		{
			name:          "removing all tools should fail",
			serverName:    "test-server",
			initialTools:  []string{"tool1", "tool2"},
			toolsToRemove: []string{"tool1", "tool2"},
			expectedError: "cannot remove all tools from server 'test-server'\nTo remove the server instead use: mcpd remove test-server",
		},
		{
			name:          "removing last tool should fail",
			serverName:    "test-server",
			initialTools:  []string{"tool1"},
			toolsToRemove: []string{"tool1"},
			expectedError: "cannot remove all tools from server 'test-server'\nTo remove the server instead use: mcpd remove test-server",
		},
		{
			name:          "removing some tools should succeed",
			serverName:    "test-server",
			initialTools:  []string{"tool1", "tool2", "tool3"},
			toolsToRemove: []string{"tool1", "tool2"},
			expectedError: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := &mockConfigForRemove{
				servers: []config.ServerEntry{
					{
						Name:  tc.serverName,
						Tools: tc.initialTools,
					},
				},
			}

			loader := &mockLoaderForRemove{cfg: cfg}
			baseCmd := &cmd.BaseCmd{}

			removeCmd, err := NewRemoveCmd(baseCmd, cmdopts.WithConfigLoader(loader))
			require.NoError(t, err)

			// Prepare arguments: server-name followed by tools to remove.
			args := append([]string{tc.serverName}, tc.toolsToRemove...)

			var out bytes.Buffer
			removeCmd.SetOut(&out)
			removeCmd.SetErr(&out)

			err = removeCmd.RunE(removeCmd, args)

			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				// Verify some tools remain.
				require.Greater(t, len(cfg.servers[0].Tools), 0)
			}
		})
	}
}

// TestRemoveCmd_ChangesTheEntryNamedExactly pins that a name one entry holds exactly removes a tool from
// that entry, in a configuration that holds two names sharing one key.
func TestRemoveCmd_ChangesTheEntryNamedExactly(t *testing.T) {
	t.Parallel()

	cfg := &mockConfigForRemove{
		servers: []config.ServerEntry{
			{
				Name:    "GitHub",
				Package: "uvx::a@1.0.0",
				Tools:   []string{"shared", "keptA"},
			},
			{
				Name:    "github",
				Package: "uvx::b@1.0.0",
				Tools:   []string{"shared", "keptB"},
			},
		},
	}

	// NOTE: The two entries must share one name key, or an exact match is the only candidate and this
	// test proves nothing.
	_, err := config.Server(cfg.servers, "GITHUB")
	require.Error(t, err)

	removeCmd, err := NewRemoveCmd(&cmd.BaseCmd{}, cmdopts.WithConfigLoader(&mockLoaderForRemove{cfg: cfg}))
	require.NoError(t, err)

	var out bytes.Buffer
	removeCmd.SetOut(&out)
	removeCmd.SetErr(&out)

	require.NoError(t, removeCmd.RunE(removeCmd, []string{"github", "shared"}))

	tools := map[string][]string{}
	for _, srv := range cfg.servers {
		tools[srv.Name] = srv.Tools
	}

	require.Equal(t, []string{"keptB"}, tools["github"])
	require.Equal(t, []string{"shared", "keptA"}, tools["GitHub"])
}

// TestRemoveCmd_RefusesANameTwoEntriesHold pins that a name neither entry holds exactly is refused and
// names both entries, rather than changing one of them.
func TestRemoveCmd_RefusesANameTwoEntriesHold(t *testing.T) {
	t.Parallel()

	cfg := &mockConfigForRemove{
		servers: []config.ServerEntry{
			{
				Name:    "GitHub",
				Package: "uvx::a@1.0.0",
				Tools:   []string{"shared", "keptA"},
			},
			{
				Name:    "github",
				Package: "uvx::b@1.0.0",
				Tools:   []string{"shared", "keptB"},
			},
		},
	}

	removeCmd, err := NewRemoveCmd(&cmd.BaseCmd{}, cmdopts.WithConfigLoader(&mockLoaderForRemove{cfg: cfg}))
	require.NoError(t, err)

	var out bytes.Buffer
	removeCmd.SetOut(&out)
	removeCmd.SetErr(&out)

	err = removeCmd.RunE(removeCmd, []string{"GITHUB", "shared"})
	require.EqualError(t, err,
		"server 'GITHUB' matches more than one entry: GitHub, github, so name one of them exactly")
	require.Equal(t, []string{"shared", "keptA"}, cfg.servers[0].Tools)
	require.Equal(t, []string{"shared", "keptB"}, cfg.servers[1].Tools)
}

// TestRemoveCmd_ReportsANameNoEntryHolds pins that naming a server the configuration does not hold is an
// error, so the command does not report success for work it did not do.
func TestRemoveCmd_ReportsANameNoEntryHolds(t *testing.T) {
	t.Parallel()

	cfg := &mockConfigForRemove{
		servers: []config.ServerEntry{
			{
				Name:    "github",
				Package: "uvx::b@1.0.0",
				Tools:   []string{"shared"},
			},
		},
	}

	removeCmd, err := NewRemoveCmd(&cmd.BaseCmd{}, cmdopts.WithConfigLoader(&mockLoaderForRemove{cfg: cfg}))
	require.NoError(t, err)

	var out bytes.Buffer
	removeCmd.SetOut(&out)
	removeCmd.SetErr(&out)

	err = removeCmd.RunE(removeCmd, []string{"absent", "shared"})
	require.EqualError(t, err, "server 'absent' not found in configuration")
}
