package args

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/cmd/options"
	"github.com/mozilla-ai/mcpd/internal/context"
	"github.com/mozilla-ai/mcpd/internal/flags"
)

type ListCmd struct {
	*cmd.BaseCmd
	ctxLoader context.Loader
}

func NewListCmd(baseCmd *cmd.BaseCmd, opt ...options.CmdOption) (*cobra.Command, error) {
	opts, err := options.NewOptions(opt...)
	if err != nil {
		return nil, err
	}

	c := &ListCmd{
		BaseCmd:   baseCmd,
		ctxLoader: opts.ContextLoader,
	}

	cobraCmd := &cobra.Command{
		Use:   "list <server-name>",
		Short: "Lists the configured command line arguments for a specific MCP server",
		Long: "Lists the configured command line arguments for a specific MCP server, " +
			"using the runtime context configuration file (e.g. `~/.config/mcpd/secrets.dev.toml`). " +
			"Arguments are shown as the file holds them, so a `${VAR}` reference is shown as " +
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

	if _, err := fmt.Fprintf(out, "Arguments for '%s':\n", server.Name); err != nil {
		return fmt.Errorf("failed to write output: %w", err)
	}

	if len(server.RawArgs) == 0 {
		if _, err := fmt.Fprintln(out, "  (No arguments set)"); err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}

		return nil
	}

	for _, arg := range server.RawArgs {
		if _, err := fmt.Fprintf(out, "  %s\n", arg); err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}
	}

	return nil
}
