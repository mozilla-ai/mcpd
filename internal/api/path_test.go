package api

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/domain"
)

func TestCanonicalPath(t *testing.T) {
	t.Parallel()

	configured := []domain.ServerName{"Notes", "time"}

	tests := []struct {
		name       string
		path       string
		want       string
		unresolved bool
	}{
		{
			name: "root is left alone",
			path: "/",
			want: "/",
		},
		{
			name: "path naming no server is left alone",
			path: "/api/v1/health",
			want: "/api/v1/health",
		},
		{
			name: "trailing slash is dropped",
			path: "/api/v1/servers/Notes/tools/write_note/",
			want: "/api/v1/servers/Notes/tools/write_note",
		},
		{
			name: "only one trailing slash is dropped",
			path: "/api/v1/servers/Notes//",
			want: "/api/v1/servers/Notes/",
		},
		{
			name: "upper case server name takes the configured spelling",
			path: "/api/v1/servers/NOTES/tools/write_note",
			want: "/api/v1/servers/Notes/tools/write_note",
		},
		{
			name: "lower case server name takes the configured spelling",
			path: "/api/v1/servers/notes/tools/write_note",
			want: "/api/v1/servers/Notes/tools/write_note",
		},
		{
			name: "server name already configured is left alone",
			path: "/api/v1/servers/time/tools/now",
			want: "/api/v1/servers/time/tools/now",
		},
		{
			name: "server name matching no entry is kept",
			path: "/api/v1/servers/UNKNOWN/tools/write_note",
			want: "/api/v1/servers/UNKNOWN/tools/write_note",
		},
		{
			name: "health route names a server too",
			path: "/api/v1/health/servers/NOTES",
			want: "/api/v1/health/servers/Notes",
		},
		{
			name: "a tool named servers is not read as a server name",
			path: "/api/v1/servers/NOTES/tools/servers",
			want: "/api/v1/servers/Notes/tools/servers",
		},
		{
			name: "server list route names no server",
			path: "/api/v1/servers",
			want: "/api/v1/servers",
		},
		{
			name: "an encoded separator stays inside its segment",
			path: "/api/v1/servers/NOTES/tools/a%2Fb",
			want: "/api/v1/servers/Notes/tools/a%2Fb",
		},
		{
			name: "a trailing slash after an encoded separator is dropped",
			path: "/api/v1/servers/NOTES/tools/a%2Fb/",
			want: "/api/v1/servers/Notes/tools/a%2Fb",
		},
		{
			name: "an encoded server name takes the configured spelling",
			path: "/api/v1/servers/%4eOTES/tools/write_note",
			want: "/api/v1/servers/Notes/tools/write_note",
		},
		{
			name: "an encoded fixed segment is not read as that segment",
			path: "/api/v1/%73ervers/NOTES/tools/write_note",
			want: "/api/v1/%73ervers/NOTES/tools/write_note",
		},
		{
			name:       "trailing space in a server name",
			path:       "/api/v1/servers/Notes /tools/write_note",
			unresolved: true,
		},
		{
			name:       "encoded trailing space in a server name",
			path:       "/api/v1/servers/Notes%20/tools/write_note",
			unresolved: true,
		},
		{
			name:       "encoded trailing tab in a tool name",
			path:       "/api/v1/servers/Notes/tools/write_note%09",
			unresolved: true,
		},
		{
			name:       "a segment that does not decode",
			path:       "/api/v1/servers/Notes/tools/%zz",
			unresolved: true,
		},
		{
			name:       "leading space in a server name",
			path:       "/api/v1/servers/ Notes/tools/write_note",
			unresolved: true,
		},
		{
			name:       "tab in a tool name",
			path:       "/api/v1/servers/Notes/tools/write_note\t",
			unresolved: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := CanonicalPath(tc.path, configured)

			if tc.unresolved {
				require.False(t, ok)
				require.Empty(t, got)

				return
			}

			require.True(t, ok)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestCanonicalPath_NoConfiguredServers(t *testing.T) {
	t.Parallel()

	got, ok := CanonicalPath("/api/v1/servers/NOTES/tools/write_note", nil)

	require.True(t, ok)
	require.Equal(t, "/api/v1/servers/NOTES/tools/write_note", got)
}
