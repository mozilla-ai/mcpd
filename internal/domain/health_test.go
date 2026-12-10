package domain

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestServerHealth_Clone(t *testing.T) {
	t.Parallel()

	latency := 100 * time.Millisecond
	checked := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	successful := checked.Add(-time.Minute)
	health := ServerHealth{
		Name:           "server",
		Status:         HealthStatusTimeout,
		Latency:        &latency,
		LastChecked:    &checked,
		LastSuccessful: &successful,
	}

	cloned := health.Clone()
	require.Equal(t, health, cloned)
	require.NotSame(t, health.Latency, cloned.Latency)
	require.NotSame(t, health.LastChecked, cloned.LastChecked)
	require.NotSame(t, health.LastSuccessful, cloned.LastSuccessful)

	unknown := ServerHealth{Name: "server", Status: HealthStatusUnknown}
	require.Equal(t, unknown, unknown.Clone())
}
