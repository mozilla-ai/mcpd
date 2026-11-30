package args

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

type RemoveCmd struct {
	*cmd.BaseCmd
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

	// mcpd config args remove time -- [arg ...] [--arg ...]
	cobraCmd := &cobra.Command{
		Use:     "remove <server-name> -- [arg ...] [--arg ...]",
		Example: "remove time -- --local-timezone",
		Short:   "Remove arguments from an MCP server's configuration",
		Long: "Remove arguments from a specified MCP server in the runtime context " +
			"configuration file (e.g. `~/.config/mcpd/secrets.dev.toml`).\n\n" +
			"This command removes ALL occurrences of each specified argument, whether they are:\n" +
			"  - Flags (e.g., --verbose, -v)\n" +
			"  - Flags with values (e.g., --config=file.json)\n" +
			"  - Positional arguments (e.g., /path/to/file)\n\n" +
			"Matching behavior:\n" +
			"  - Specifying '--verbose' removes ALL '--verbose' variants (--verbose, --verbose=true, etc.)\n" +
			"  - Specifying '--port=8080' removes ONLY exact matches of '--port=8080'\n" +
			"  - If an argument appears multiple times, all instances are removed",
		RunE: c.run,
		Args: cobra.MinimumNArgs(2), // server-name + args ...
	}

	return cobraCmd, nil
}

func (c *RemoveCmd) run(cmd *cobra.Command, args []string) error {
	// NOTE: The name is passed on untrimmed, so a stored key keeping whitespace can be named exactly.
	serverName := args[0]
	if strings.TrimSpace(serverName) == "" {
		return fmt.Errorf("server-name is required")
	}

	argVars := args[1:]
	argMap := make(map[string]struct{}, len(argVars))
	for _, key := range argVars {
		key = strings.TrimSpace(key)
		argMap[key] = struct{}{}
	}

	cfg, err := c.ctxLoader.Load(flags.RuntimeFile)
	if err != nil {
		return fmt.Errorf("failed to load execution context config: %w", err)
	}

	serverCtx, ok := cfg.Get(serverName)
	if !ok {
		return fmt.Errorf("server '%s' not found in configuration", serverName)
	}

	toRemove := slices.Collect(maps.Keys(argMap))
	filtered := config.RemoveMatchingFlags(serverCtx.RawArgs, toRemove)

	// Update the args, and the server.
	serverCtx = serverCtx.WithArgs(filtered)

	res, err := cfg.Upsert(serverCtx)
	if err != nil {
		return fmt.Errorf("error removing arguments for server '%s': %w", serverCtx.Name, err)
	}

	sorted := slices.Sorted(maps.Keys(argMap))

	var msg string
	switch res {
	case context.Noop:
		msg = fmt.Sprintf(
			"No changes — specified arguments not present on server '%s': %v",
			serverCtx.Name, sorted,
		)
	default:
		msg = fmt.Sprintf(
			"✓ Arguments removed for server '%s' (operation: %s): %v",
			serverCtx.Name, string(res), sorted,
		)
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), msg); err != nil {
		return fmt.Errorf("failed to write output: %w", err)
	}

	return nil
}
