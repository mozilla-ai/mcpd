package env

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/cmd/options"
	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/context"
	"github.com/mozilla-ai/mcpd/internal/flags"
)

type ListCmd struct {
	*cmd.BaseCmd
	cfgLoader config.Loader
	ctxLoader context.Loader
}

func NewListCmd(baseCmd *cmd.BaseCmd, opt ...options.CmdOption) (*cobra.Command, error) {
	opts, err := options.NewOptions(opt...)
	if err != nil {
		return nil, err
	}

	c := &ListCmd{
		BaseCmd:   baseCmd,
		cfgLoader: opts.ConfigLoader,
		ctxLoader: opts.ContextLoader,
	}

	cobraCmd := &cobra.Command{
		Use:   "list <server-name>",
		Short: "Lists configured environment variables for a specific MCP server",
		Long: "Lists configured environment variables for a specific MCP server, using the " +
			"runtime context configuration file (e.g. `~/.config/mcpd/secrets.dev.toml`). " +
			"Values are shown as the file holds them, so a `${VAR}` reference is shown as " +
			"written rather than resolved.",
		RunE: c.run,
		Args: cobra.MinimumNArgs(1), // server-name
	}

	return cobraCmd, nil
}

func (c *ListCmd) run(cmd *cobra.Command, args []string) error {
	// NOTE: The name is passed on untrimmed, so a stored key keeping whitespace can be named exactly.
	serverName := args[0]
	if strings.TrimSpace(serverName) == "" {
		return fmt.Errorf("server-name is required")
	}

	cfg, err := c.ctxLoader.Load(flags.RuntimeFile)
	if err != nil {
		return fmt.Errorf("failed to load execution context config: %w", err)
	}

	server, ok := cfg.Get(serverName)
	if !ok {
		return fmt.Errorf("server '%s' not found in configuration", serverName)
	}

	out := cmd.OutOrStdout()

	if _, err := fmt.Fprintf(out, "Environment variables for '%s':\n", server.Name); err != nil {
		return fmt.Errorf("failed to write output: %w", err)
	}

	if len(server.RawEnv) == 0 {
		if _, err := fmt.Fprintln(out, "  (No environment variables set)"); err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}

		return nil
	}

	for _, k := range slices.Sorted(maps.Keys(server.RawEnv)) {
		if _, err := fmt.Fprintf(out, "  %s = %s\n", k, server.RawEnv[k]); err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}
	}

	return nil
}
