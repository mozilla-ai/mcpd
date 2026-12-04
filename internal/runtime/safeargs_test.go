package runtime

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/context"
)

// TestSafeArgs_ReadsAContextHoldingOnlyItsStoredForm pins that filtering does not depend on the resolved
// form having been computed in advance, because a context can be built from its stored form alone.
func TestSafeArgs_ReadsAContextHoldingOnlyItsStoredForm(t *testing.T) {
	t.Setenv("PROBE_VALUE", "resolved")

	srv := &Server{
		ServerEntry: config.ServerEntry{Name: "s"},
		ServerExecutionContext: context.NewExportedContext(
			"s",
			[]string{"--token=${PROBE_VALUE}", "--plain"},
			nil,
		),
	}

	require.Equal(t, []string{"--token=resolved", "--plain"}, srv.SafeArgs())
}
