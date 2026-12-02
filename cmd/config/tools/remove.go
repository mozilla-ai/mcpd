package tools

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	cmdopts "github.com/mozilla-ai/mcpd/internal/cmd/options"
	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/flags"
)

type RemoveCmd struct {
	*cmd.BaseCmd
	cfgLoader config.Loader
	Tools     []string
}

func NewRemoveCmd(baseCmd *cmd.BaseCmd, opt ...cmdopts.CmdOption) (*cobra.Command, error) {
	opts, err := cmdopts.NewOptions(opt...)
	if err != nil {
		return nil, err
	}

	c := &RemoveCmd{
		BaseCmd:   baseCmd,
		cfgLoader: opts.ConfigLoader,
	}

	// mcpd config tools remove time TOOL [TOOL ...]
	cobraCmd := &cobra.Command{
		Use:   "remove <server-name> TOOL [TOOL ...]",
		Short: "Remove allowed-listed tools for an MCP server from configuration",
		Long: "Remove allowed-listed tools for an MCP server from configuration, " +
			"if the specified tools are present in config they will be removed",
		RunE: c.run,
		Args: cobra.MinimumNArgs(2), // server-name + TOOL ...
	}

	return cobraCmd, nil
}

func (c *RemoveCmd) run(cmd *cobra.Command, args []string) error {
	// NOTE: The name is passed on untrimmed, so a stored name keeping whitespace can be named exactly.
	serverName := args[0]
	if strings.TrimSpace(serverName) == "" {
		return fmt.Errorf("server-name is required")
	}

	tools := args[1:]
	toolsMap := make(map[string]struct{}, len(tools))
	for _, key := range tools {
		key = strings.TrimSpace(key)
		toolsMap[key] = struct{}{}
	}

	cfg, err := c.cfgLoader.Load(flags.ConfigFile)
	if err != nil {
		return err
	}

	srv, err := config.Server(cfg.ListServers(), serverName)
	if err != nil {
		return err
	}

	// NOTE: The entry shares the configuration's own tool slice, so it is copied before an element is
	// removed.
	srv.Tools = slices.Clone(srv.Tools)

	removed := map[string]struct{}{}

	for k := range toolsMap {
		if idx := slices.Index(srv.Tools, k); idx >= 0 {
			srv.Tools = slices.Delete(srv.Tools, idx, idx+1)
			removed[k] = struct{}{}
		}
	}

	// Validate that at least one tool remains.
	if len(srv.Tools) == 0 {
		return fmt.Errorf("cannot remove all tools from server '%s'\n"+
			"To remove the server instead use: mcpd remove %s", srv.Name, srv.Name)
	}

	// The stored name is used rather than the supplied one, because the lookup above matched without
	// regard to case and the configuration holds only the spelling it was written with.
	if err := cfg.UpdateServer(srv); err != nil {
		return fmt.Errorf("unable to remove tools for server '%s': %w", srv.Name, err)
	}

	msg := "✓ Command completed successfully, no tools required removal\n"
	if len(removed) > 0 {
		msg = fmt.Sprintf("✓ Tools removed for server '%s': %v\n", srv.Name, slices.Collect(maps.Keys(removed)))
	}

	if _, err := fmt.Fprint(cmd.OutOrStdout(), msg); err != nil {
		return err
	}

	return nil
}
