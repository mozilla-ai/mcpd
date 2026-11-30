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

type RemoveCmd struct {
	*cmd.BaseCmd
	EnvVars   []string
	ctxLoader context.Loader
}

func NewRemoveCmd(baseCmd *cmd.BaseCmd, opt ...options.CmdOption) (*cobra.Command, error) {
	opts, err := options.NewOptions(opt...)
	if err != nil {
		return nil, err
	}

	c := &RemoveCmd{
		BaseCmd:   baseCmd,
		ctxLoader: opts.ContextLoader,
	}

	// mcpd config env remove time KEY [KEY ...]
	cobraCmd := &cobra.Command{
		Use:   "remove <server-name> KEY [KEY ...]",
		Short: "Remove environment variables for an MCP server",
		Long: "Remove environment variables for a specified MCP server in the " +
			"runtime context configuration file (e.g. `~/.config/mcpd/secrets.dev.toml`)",
		RunE: c.run,
		Args: cobra.MinimumNArgs(2), // server-name + KEY ...
	}

	return cobraCmd, nil
}

func (c *RemoveCmd) run(cmd *cobra.Command, args []string) error {
	// NOTE: The name is passed on untrimmed, so a stored key keeping whitespace can be named exactly.
	serverName := args[0]
	if strings.TrimSpace(serverName) == "" {
		return fmt.Errorf("server-name is required")
	}

	envVars := args[1:]
	envMap := make(map[string]struct{}, len(envVars))
	for _, key := range envVars {
		key = strings.TrimSpace(key)
		envMap[key] = struct{}{}
	}

	cfg, err := c.ctxLoader.Load(flags.RuntimeFile)
	if err != nil {
		return fmt.Errorf("failed to load execution context config: %w", err)
	}

	serverCtx, ok := cfg.Get(serverName)
	if !ok {
		return fmt.Errorf("server '%s' not found in configuration", serverName)
	}

	working := maps.Clone(serverCtx.RawEnv)
	for key := range envMap {
		delete(working, key)
	}

	serverCtx = serverCtx.WithEnv(working)

	res, err := cfg.Upsert(serverCtx)
	if err != nil {
		return fmt.Errorf("error removing environment variables for server '%s': %w", serverCtx.Name, err)
	}

	keys := slices.Sorted(maps.Keys(envMap))

	var msg string
	switch res {
	case context.Noop:
		msg = fmt.Sprintf(
			"No changes — specified environment variables not present on server '%s': %v",
			serverCtx.Name, keys,
		)
	default:
		msg = fmt.Sprintf(
			"✓ Environment variables removed for server '%s' (operation: %s): %v",
			serverCtx.Name, string(res), keys,
		)
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), msg); err != nil {
		return fmt.Errorf("failed to write output: %w", err)
	}

	return nil
}
