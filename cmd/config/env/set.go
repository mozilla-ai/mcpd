package env

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/cmd/options"
	"github.com/mozilla-ai/mcpd/internal/context"
	"github.com/mozilla-ai/mcpd/internal/flags"
)

type SetCmd struct {
	*cmd.BaseCmd
	ctxLoader context.Loader
}

func NewSetCmd(baseCmd *cmd.BaseCmd, opt ...options.CmdOption) (*cobra.Command, error) {
	opts, err := options.NewOptions(opt...)
	if err != nil {
		return nil, err
	}

	c := &SetCmd{
		BaseCmd:   baseCmd,
		ctxLoader: opts.ContextLoader,
	}

	cobraCmd := &cobra.Command{
		Use:   "set <server-name> KEY=VALUE [KEY=VALUE ...]",
		Short: "Set or update environment variables for an MCP server",
		Long: "Set or update environment variables for a specified MCP server in the " +
			"runtime context configuration file (e.g. `~/.config/mcpd/secrets.dev.toml`)",
		RunE: c.run,
		Args: cobra.MinimumNArgs(2), // server_name and KEY=VALUE
	}

	return cobraCmd, nil
}

func (c *SetCmd) run(cmd *cobra.Command, args []string) error {
	// NOTE: The name is passed on untrimmed, so a stored key keeping whitespace can be named exactly.
	serverName := args[0]
	if strings.TrimSpace(serverName) == "" {
		return fmt.Errorf("server-name is required")
	}

	envVars := args[1:]
	envMap := make(map[string]string, len(envVars))
	for _, kvp := range envVars {
		parts := strings.SplitN(kvp, "=", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
			return fmt.Errorf("invalid environment variable format: '%s', expected KEY=VALUE", kvp)
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		envMap[key] = value
	}

	cfg, err := c.ctxLoader.Load(flags.RuntimeFile)
	if err != nil {
		return fmt.Errorf("failed to load execution context config: %w", err)
	}

	server, exists := cfg.Get(serverName)
	if !exists {
		// NOTE: A new entry is stored under the trimmed name, so it is named that way here to report it.
		server.Name = strings.TrimSpace(serverName)
	}

	working := maps.Clone(server.RawEnv)
	if working == nil {
		working = map[string]string{}
	}

	// Merge or overwrite environment variables.
	maps.Copy(working, envMap)

	server = server.WithEnv(working)

	res, err := cfg.Upsert(server)
	if err != nil {
		return fmt.Errorf("error setting environment variables for server '%s': %w", server.Name, err)
	}

	keys := slices.Sorted(maps.Keys(envMap))

	var msg string
	switch res {
	case context.Noop:
		msg = fmt.Sprintf(
			"No changes — environment variables already match for server '%s': %v",
			server.Name, keys,
		)
	default:
		msg = fmt.Sprintf(
			"✓ Environment variables set for server '%s' (operation: %s): %v",
			server.Name, string(res), keys,
		)
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), msg); err != nil {
		return fmt.Errorf("failed to write output: %w", err)
	}

	return nil
}
