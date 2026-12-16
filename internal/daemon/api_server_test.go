package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/hashicorp/go-hclog"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/domain"
	"github.com/mozilla-ai/mcpd/internal/errors"
)

// testLocalAddr is the loopback address the test daemon binds, and the Host a local client sends.
const testLocalAddr = "127.0.0.1:8090"

// testRoutableAddr is the routable address the published container image binds.
const testRoutableAddr = "0.0.0.0:8090"

// mockMCPClientWithToolResult returns a successful tool result, so a permitted request reaches 200
// and a test can tell a served request from one refused or failed further down.
type mockMCPClientWithToolResult struct {
	*mockMCPClient
}

func (c *mockMCPClientWithToolResult) CallTool(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{mcp.TextContent{Type: "text", Text: "ok"}},
	}, nil
}

// ListTools reports the tools the handler is built with.
func (c *mockMCPClientWithToolResult) ListTools(
	_ context.Context,
	_ mcp.ListToolsRequest,
) (*mcp.ListToolsResult, error) {
	return &mcp.ListToolsResult{
		Tools: []mcp.Tool{{Name: "write_note"}, {Name: "read_note"}},
	}, nil
}

// mockMCPClientWithSlashTool reports one tool whose name holds a path separator, so a caller has to
// percent-encode it to keep the name one path segment.
type mockMCPClientWithSlashTool struct {
	*mockMCPClient
}

func (c *mockMCPClientWithSlashTool) CallTool(
	_ context.Context,
	_ mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{mcp.TextContent{Type: "text", Text: "ok"}},
	}, nil
}

// ListTools reports the tools the handler is built with.
func (c *mockMCPClientWithSlashTool) ListTools(
	_ context.Context,
	_ mcp.ListToolsRequest,
) (*mcp.ListToolsResult, error) {
	return &mcp.ListToolsResult{
		Tools: []mcp.Tool{{Name: "a/b"}},
	}, nil
}

// newTestAPIHandler builds the full API handler for a daemon bound to a loopback address.
func newTestAPIHandler(t *testing.T, opt ...APIOption) http.Handler {
	t.Helper()

	return newTestAPIHandlerForAddr(t, testLocalAddr, opt...)
}

// newTestAPIHandlerForAddr builds the full API handler for a daemon bound to addr, with one
// server and one tool registered.
func newTestAPIHandlerForAddr(t *testing.T, addr string, opt ...APIOption) http.Handler {
	t.Helper()

	return newTestAPIHandlerForServer(t, addr, domain.ServerName("notes"), opt...)
}

// newTestAPIHandlerForServer builds the full API handler for a daemon bound to addr, with name
// registered as its only server.
func newTestAPIHandlerForServer(
	t *testing.T,
	addr string,
	name domain.ServerName,
	opt ...APIOption,
) http.Handler {
	t.Helper()

	clients := NewClientManager()
	clients.Add(
		name,
		&mockMCPClientWithToolResult{mockMCPClient: &mockMCPClient{}},
		[]domain.ToolName{"write_note", "read_note"},
	)

	deps, err := NewAPIDependencies(
		hclog.NewNullLogger(),
		clients,
		NewHealthTracker([]domain.ServerName{name}),
		addr,
	)
	require.NoError(t, err)

	server, err := NewAPIServer(deps, opt...)
	require.NoError(t, err)

	handler, _, err := server.handler(context.Background())
	require.NoError(t, err)

	return handler
}

// Test helper to create a chi mux for testing
func testNewChiMux(t *testing.T) *chi.Mux {
	t.Helper()
	return chi.NewMux()
}

func TestAPIServer_ApplyCORS(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		corsConfig  CORSConfig
		expectLog   string
		expectPanic bool
	}{
		{
			name: "basic CORS configuration",
			corsConfig: CORSConfig{
				Enabled:          true,
				AllowOrigins:     []string{"http://localhost:3000", "https://example.com"},
				AllowMethods:     []string{"GET", "POST", "PUT"},
				AllowedHeaders:   []string{"Content-Type", "Authorization"},
				ExposedHeaders:   []string{"X-Total-Count"},
				AllowCredentials: true,
				MaxAge:           5 * time.Minute,
			},
			expectLog: "Enabling CORS",
		},
		{
			name: "wildcard origin with credentials - should force credentials to false",
			corsConfig: CORSConfig{
				Enabled:          true,
				AllowOrigins:     []string{"http://localhost:3000", "*", "https://example.com"},
				AllowMethods:     []string{"GET", "POST"},
				AllowedHeaders:   []string{"Content-Type"},
				AllowCredentials: true, // This should be overridden to false
				MaxAge:           10 * time.Minute,
			},
			expectLog: "Enabling CORS",
		},
		{
			name: "single wildcard origin",
			corsConfig: CORSConfig{
				Enabled:          true,
				AllowOrigins:     []string{"*"},
				AllowMethods:     []string{"GET", "POST", "OPTIONS"},
				AllowedHeaders:   []string{"Content-Type"},
				AllowCredentials: false,
				MaxAge:           1 * time.Hour,
			},
			expectLog: "Enabling CORS",
		},
		{
			name: "origins with whitespace should be trimmed",
			corsConfig: CORSConfig{
				Enabled:      true,
				AllowOrigins: []string{"  http://localhost:3000  ", " https://example.com ", "http://test.com"},
				AllowMethods: []string{"GET"},
			},
			expectLog: "Enabling CORS",
		},
		{
			name: "empty origins list",
			corsConfig: CORSConfig{
				Enabled:      true,
				AllowOrigins: []string{},
				AllowMethods: []string{"GET", "POST"},
			},
			expectLog: "Enabling CORS",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Create test logger to capture output
			logger := hclog.NewNullLogger()

			// Create basic APIServer with test CORS config
			server := &APIServer{
				logger: logger,
				cors:   tc.corsConfig,
			}

			// Create a basic chi mux for testing
			mux := testNewChiMux(t)

			// Apply CORS should not panic and should configure middleware
			if tc.expectPanic {
				require.Panics(t, func() {
					server.applyCORS(mux)
				})
				return
			}

			require.NotPanics(t, func() {
				server.applyCORS(mux)
			})

			// Note: We can't easily verify the internal CORS configuration changes
			// without inspecting the internal state of chi-cors middleware,
			// but the applyCORS method contains the security logic and we've tested it doesn't panic
		})
	}
}

func TestAPIServer_ApplyCORS_WildcardSecurityLogic(t *testing.T) {
	t.Parallel()

	t.Run("wildcard origin security - prevents credentials", func(t *testing.T) {
		t.Parallel()

		logger := hclog.NewNullLogger()
		server := &APIServer{
			logger: logger,
			cors: CORSConfig{
				Enabled:          true,
				AllowOrigins:     []string{"http://example.com", "*", "http://test.com"},
				AllowCredentials: true, // This should be overridden
			},
		}

		mux := testNewChiMux(t)

		// This should not panic and should handle the security issue internally
		require.NotPanics(t, func() {
			server.applyCORS(mux)
		})

		// The applyCORS method should have:
		// 1. Set AllowedOrigins to just ["*"]
		// 2. Set AllowCredentials to false
		// We can't directly verify this without accessing internal state,
		// but we've tested the method doesn't panic and the logic is clearly implemented
	})

	t.Run("origin trimming behavior", func(t *testing.T) {
		t.Parallel()

		logger := hclog.NewNullLogger()
		server := &APIServer{
			logger: logger,
			cors: CORSConfig{
				Enabled:      true,
				AllowOrigins: []string{"  http://localhost:3000  ", "\thttps://example.com\n", " http://test.com "},
			},
		}

		mux := testNewChiMux(t)

		// Should handle whitespace in origins without panicking
		require.NotPanics(t, func() {
			server.applyCORS(mux)
		})
	})
}

func TestAPIServer_CORSIntegration(t *testing.T) {
	t.Parallel()

	t.Run("CORS disabled - applyCORS should not be called", func(t *testing.T) {
		t.Parallel()

		deps, err := NewAPIDependencies(
			hclog.NewNullLogger(),
			NewClientManager(),
			NewHealthTracker([]domain.ServerName{"test-server"}),
			"localhost:8090",
		)
		require.NoError(t, err)

		// Create server with CORS disabled (default)
		server, err := NewAPIServer(deps)
		require.NoError(t, err)
		require.False(t, server.cors.Enabled)

		// This is more of an integration test - in actual usage,
		// applyCORS would only be called when CORS is enabled
	})

	t.Run("CORS enabled with various configurations", func(t *testing.T) {
		t.Parallel()

		deps, err := NewAPIDependencies(
			hclog.NewNullLogger(),
			NewClientManager(),
			NewHealthTracker([]domain.ServerName{"test-server"}),
			"localhost:8090",
		)
		require.NoError(t, err)

		corsConfigs := []struct {
			name    string
			options []APIOption
		}{
			{
				name: "basic CORS with origins",
				options: []APIOption{
					WithCORSEnabled(true),
					WithCORSAllowOrigins([]string{"http://localhost:3000", "https://app.example.com"}),
				},
			},
			{
				name: "CORS with all options",
				options: []APIOption{
					WithCORSEnabled(true),
					WithCORSAllowOrigins([]string{"http://localhost:3000"}),
					WithCORSAllowMethods([]string{"GET", "POST", "PUT", "DELETE"}),
					WithCORSAllowHeaders([]string{"Content-Type", "Authorization", "X-API-Key"}),
					WithCORSExposeHeaders([]string{"X-Total-Count", "X-Page-Count"}),
					WithCORSAllowCredentials(true),
					WithCORSMaxAge(1 * time.Hour),
				},
			},
			{
				name: "CORS with wildcard",
				options: []APIOption{
					WithCORSEnabled(true),
					WithCORSAllowOrigins([]string{"*"}),
					WithCORSAllowCredentials(false), // Required with wildcard
				},
			},
		}

		for _, config := range corsConfigs {
			t.Run(config.name, func(t *testing.T) {
				t.Parallel()

				server, err := NewAPIServer(deps, config.options...)
				require.NoError(t, err)
				require.True(t, server.cors.Enabled)

				// Verify CORS can be applied without panicking
				mux := testNewChiMux(t)
				require.NotPanics(t, func() {
					server.applyCORS(mux)
				})
			})
		}
	})
}

// TestAPIServer_CrossSiteToolCallRefused covers a page that omits Content-Type so the browser
// sends the request without asking permission first. The host is the daemon's own, so only the
// origin can refuse it.
func TestAPIServer_CrossSiteToolCallRefused(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/servers/notes/tools/write_note",
		strings.NewReader(`{"text":"canary"}`),
	)
	req.Host = testLocalAddr
	req.Header.Del("Content-Type")
	req.Header.Set("Origin", "http://evil.example")

	rec := httptest.NewRecorder()
	newTestAPIHandler(t).ServeHTTP(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
}

// TestAPIServer_LocalClientStillServed confirms the refusals here do not reach a client that
// sends no Origin header, such as a command line tool, an SDK or a service on an internal network.
func TestAPIServer_LocalClientStillServed(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)
	req.Host = testLocalAddr

	rec := httptest.NewRecorder()
	newTestAPIHandler(t).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "notes")
}

// TestAPIServer_PluginSeesCanonicalPath covers a plugin that compares request paths exactly. Every
// spelling the API accepts for one tool must reach the plugin as one path, or a plugin that refuses
// that path admits another spelling of it.
func TestAPIServer_PluginSeesCanonicalPath(t *testing.T) {
	t.Parallel()

	// The configured name carries case, so a rewrite to the configured spelling is distinguishable
	// from a rewrite to lower case.
	const configuredName = "Notes"

	canonical := "/api/v1/servers/" + configuredName + "/tools/write_note"

	tests := []struct {
		name    string
		path    string
		refused bool
	}{
		{
			name: "canonical path",
			path: canonical,
		},
		{
			name: "trailing slash",
			path: canonical + "/",
		},
		{
			name: "upper case server name",
			path: "/api/v1/servers/NOTES/tools/write_note",
		},
		{
			name: "lower case server name",
			path: "/api/v1/servers/notes/tools/write_note",
		},
		{
			name:    "trailing space in server name",
			path:    "/api/v1/servers/Notes%20/tools/write_note",
			refused: true,
		},
		{
			name:    "leading space in server name",
			path:    "/api/v1/servers/%20Notes/tools/write_note",
			refused: true,
		},
		{
			name:    "trailing tab in server name",
			path:    "/api/v1/servers/Notes%09/tools/write_note",
			refused: true,
		},
		{
			name:    "trailing space in tool name",
			path:    canonical + "%20",
			refused: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var seen []string
			recordPath := func(_ context.Context) (func(http.Handler) http.Handler, error) {
				return func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						seen = append(seen, r.URL.Path)
						next.ServeHTTP(w, r)
					})
				}, nil
			}

			handler := newTestAPIHandlerForServer(
				t,
				testLocalAddr,
				domain.ServerName(configuredName),
				WithMiddlewareProvider(recordPath),
			)

			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{}`))
			req.Host = testLocalAddr
			req.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if tc.refused {
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Empty(t, seen, "a refused spelling must not reach a plugin")

				return
			}

			require.Equal(t, http.StatusOK, rec.Code, "spelling must reach the tool")
			require.Equal(t, []string{canonical}, seen)
		})
	}
}

// TestAPIServer_EncodedSeparatorIsNotATrailingSlash covers an encoded separator at the end of a tool
// name. It belongs to the name, so it names a tool the server does not report rather than naming the
// tool it is appended to.
func TestAPIServer_EncodedSeparatorIsNotATrailingSlash(t *testing.T) {
	t.Parallel()

	var seen []string
	recordPath := func(_ context.Context) (func(http.Handler) http.Handler, error) {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.URL.Path)
				next.ServeHTTP(w, r)
			})
		}, nil
	}

	handler := newTestAPIHandler(t, WithMiddlewareProvider(recordPath))

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/servers/notes/tools/write_note%2F",
		strings.NewReader(`{}`),
	)
	req.Host = testLocalAddr
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.GreaterOrEqual(t, rec.Code, http.StatusBadRequest, "must not reach the tool")
	require.Equal(t, []string{"/api/v1/servers/notes/tools/write_note/"}, seen)
}

// TestAPIServer_PluginSeesCanonicalPathWithEncodedSeparator covers a tool whose name holds a path
// separator, which a caller sends percent-encoded. The encoding is what keeps the name one path
// segment, so canonicalizing the path must not decode it away.
func TestAPIServer_PluginSeesCanonicalPathWithEncodedSeparator(t *testing.T) {
	t.Parallel()

	const (
		configuredName = "Notes"
		toolName       = "a/b"
	)

	// The plugin reads the decoded path, so one segment holding an encoded separator reaches it as
	// two. No route nests under a tool name, so no other route carries that path.
	canonical := "/api/v1/servers/" + configuredName + "/tools/" + toolName

	tests := []struct {
		name string
		path string
	}{
		{
			name: "configured case server name",
			path: "/api/v1/servers/Notes/tools/a%2Fb",
		},
		{
			name: "upper case server name",
			path: "/api/v1/servers/NOTES/tools/a%2Fb",
		},
		{
			name: "lower case server name",
			path: "/api/v1/servers/notes/tools/a%2Fb",
		},
		{
			name: "trailing slash after an encoded separator",
			path: "/api/v1/servers/notes/tools/a%2Fb/",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var seen []string
			recordPath := func(_ context.Context) (func(http.Handler) http.Handler, error) {
				return func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						seen = append(seen, r.URL.Path)
						next.ServeHTTP(w, r)
					})
				}, nil
			}

			clients := NewClientManager()
			clients.Add(
				domain.ServerName(configuredName),
				&mockMCPClientWithSlashTool{mockMCPClient: &mockMCPClient{}},
				[]domain.ToolName{toolName},
			)

			deps, err := NewAPIDependencies(
				hclog.NewNullLogger(),
				clients,
				NewHealthTracker([]domain.ServerName{configuredName}),
				testLocalAddr,
			)
			require.NoError(t, err)

			server, err := NewAPIServer(deps, WithMiddlewareProvider(recordPath))
			require.NoError(t, err)

			handler, _, err := server.handler(context.Background())
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{}`))
			req.Host = testLocalAddr
			req.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, "spelling must reach the tool")
			require.Equal(t, []string{canonical}, seen)
		})
	}
}

// TestAPIServer_RebindingReadRefused covers the case an origin allowlist cannot see. A browser
// omits Origin on a same-origin GET, and a rebound page is same-origin with the daemon.
func TestAPIServer_RebindingReadRefused(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)
	req.Host = "evil.example:8090"

	rec := httptest.NewRecorder()
	newTestAPIHandler(t).ServeHTTP(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.NotContains(t, rec.Body.String(), "notes")
}

// TestAPIServer_RebindingReadRefusedWithoutFetchMetadata covers the request a rebound page on a
// plain HTTP origin actually sends. A browser omits fetch metadata for a URL that is not
// potentially trustworthy, and omits Origin on a same-origin GET.
func TestAPIServer_RebindingReadRefusedWithoutFetchMetadata(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)
	req.Host = "evil.example:8090"

	rec := httptest.NewRecorder()
	newTestAPIHandlerForAddr(t, testRoutableAddr).ServeHTTP(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.NotContains(t, rec.Body.String(), "notes")
}

// TestAPIServer_RebindingToolCallRefused covers a page that has rebound its own name to the
// daemon address, so the browser treats the daemon as same origin and can read the reply.
func TestAPIServer_RebindingToolCallRefused(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/servers/notes/tools/read_note",
		strings.NewReader(`{}`),
	)
	req.Host = "evil.example:8090"
	req.Header.Del("Content-Type")
	req.Header.Set("Origin", "http://evil.example:8090")

	rec := httptest.NewRecorder()
	newTestAPIHandler(t).ServeHTTP(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
}

// TestAPIServer_RoutableBindRefusesUnconfiguredHost covers a deployment reached by a service
// name, an ingress hostname or a proxy that does not rewrite Host. The daemon cannot work the
// name out, so it must be configured.
func TestAPIServer_RoutableBindRefusesUnconfiguredHost(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)
	req.Host = "mcpd.default.svc.cluster.local:8090"

	rec := httptest.NewRecorder()
	newTestAPIHandlerForAddr(t, testRoutableAddr).ServeHTTP(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.NotContains(t, rec.Body.String(), "notes")
}

// TestAPIServer_RoutableBindServesConfiguredHost covers the same deployment once the operator
// has named the host.
func TestAPIServer_RoutableBindServesConfiguredHost(t *testing.T) {
	t.Parallel()

	handler := newTestAPIHandlerForAddr(
		t,
		testRoutableAddr,
		WithAllowedHosts([]string{"mcpd.default.svc.cluster.local"}),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)
	req.Host = "mcpd.default.svc.cluster.local:8090"

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "notes")
}

// TestAPIServer_RoutableBindWildcardServesAnyHost covers an operator who cannot enumerate the
// names clients use and has opted out of the check.
func TestAPIServer_RoutableBindWildcardServesAnyHost(t *testing.T) {
	t.Parallel()

	handler := newTestAPIHandlerForAddr(t, testRoutableAddr, WithAllowedHosts([]string{"*"}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)
	req.Host = "anything.example:8090"

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
}

// TestAPIServer_SameOriginCallServed covers the daemon's own API documentation page, which calls
// the API from the daemon's own origin and needs no configuration to do so.
func TestAPIServer_SameOriginCallServed(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/servers/notes/tools/write_note",
		strings.NewReader(`{"text":"canary"}`),
	)
	req.Host = testLocalAddr
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+testLocalAddr)

	rec := httptest.NewRecorder()
	newTestAPIHandler(t).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
}

// TestAPIServer_TrailingSlashStillServed covers a client that addresses a collection route with a
// trailing slash, which the API has always read as the route without one.
func TestAPIServer_TrailingSlashStillServed(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers/", nil)
	req.Host = testLocalAddr

	rec := httptest.NewRecorder()
	newTestAPIHandler(t).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "notes")
}

// TestAPIServer_WildcardOriginPermitsCalls covers an operator who allowed every origin. The
// daemon honors that, so the gate must not refuse the request.
func TestAPIServer_WildcardOriginPermitsCalls(t *testing.T) {
	t.Parallel()

	handler := newTestAPIHandler(t, WithCORSEnabled(true), WithCORSAllowOrigins([]string{"*"}))

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/servers/notes/tools/write_note",
		strings.NewReader(`{"text":"canary"}`),
	)
	req.Host = testLocalAddr
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
}

func TestMapError(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()

	tests := []struct {
		name           string
		err            error
		expectedStatus int
	}{
		{
			name:           "ErrBadRequest maps to 400",
			err:            errors.ErrBadRequest,
			expectedStatus: 400,
		},
		{
			name:           "ErrServerNotFound maps to 404",
			err:            errors.ErrServerNotFound,
			expectedStatus: 404,
		},
		{
			name:           "ErrToolsNotFound maps to 404",
			err:            errors.ErrToolsNotFound,
			expectedStatus: 404,
		},
		{
			name:           "ErrHealthNotTracked maps to 404",
			err:            errors.ErrHealthNotTracked,
			expectedStatus: 404,
		},
		{
			name:           "ErrToolForbidden maps to 403",
			err:            errors.ErrToolForbidden,
			expectedStatus: 403,
		},
		{
			name:           "ErrToolListFailed maps to 502",
			err:            errors.ErrToolListFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrToolCallFailed maps to 502",
			err:            errors.ErrToolCallFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrToolCallFailedUnknown maps to 502",
			err:            errors.ErrToolCallFailedUnknown,
			expectedStatus: 502,
		},
		{
			name:           "ErrPromptNotFound maps to 404",
			err:            errors.ErrPromptNotFound,
			expectedStatus: 404,
		},
		{
			name:           "ErrPromptForbidden maps to 403",
			err:            errors.ErrPromptForbidden,
			expectedStatus: 403,
		},
		{
			name:           "ErrPromptListFailed maps to 502",
			err:            errors.ErrPromptListFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrPromptGenerationFailed maps to 502",
			err:            errors.ErrPromptGenerationFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrPromptsNotImplemented maps to 501",
			err:            errors.ErrPromptsNotImplemented,
			expectedStatus: 501,
		},
		{
			name:           "ErrResourceNotFound maps to 404",
			err:            errors.ErrResourceNotFound,
			expectedStatus: 404,
		},
		{
			name:           "ErrResourceForbidden maps to 403",
			err:            errors.ErrResourceForbidden,
			expectedStatus: 403,
		},
		{
			name:           "ErrResourceListFailed maps to 502",
			err:            errors.ErrResourceListFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrResourceTemplateListFailed maps to 502",
			err:            errors.ErrResourceTemplateListFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrResourceReadFailed maps to 502",
			err:            errors.ErrResourceReadFailed,
			expectedStatus: 502,
		},
		{
			name:           "ErrResourcesNotImplemented maps to 501",
			err:            errors.ErrResourcesNotImplemented,
			expectedStatus: 501,
		},
		{
			name:           "Unknown error maps to 500",
			err:            fmt.Errorf("unknown error"),
			expectedStatus: 500,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			statusErr := mapError(logger, tc.err)
			require.Equal(t, tc.expectedStatus, statusErr.GetStatus())
		})
	}
}

func TestNewAPIServer_AppliesDefaults(t *testing.T) {
	t.Parallel()
	t.Helper()

	deps, err := NewAPIDependencies(
		hclog.NewNullLogger(),
		NewClientManager(),
		NewHealthTracker([]domain.ServerName{"test-server"}),
		"localhost:8090",
	)
	require.NoError(t, err)

	// Test with no options - should get defaults
	server, err := NewAPIServer(deps)
	require.NoError(t, err)
	require.NotNil(t, server)
	require.Equal(t, DefaultAPIShutdownTimeout(), server.shutdownTimeout)
	require.False(t, server.cors.Enabled)

	// Test with some options - should get defaults + overrides
	server2, err := NewAPIServer(deps, WithShutdownTimeout(10*time.Second), WithCORSEnabled(true))
	require.NoError(t, err)
	require.NotNil(t, server2)
	require.Equal(t, 10*time.Second, server2.shutdownTimeout)
	require.True(t, server2.cors.Enabled)

	// Test with nil options - should still work
	server3, err := NewAPIServer(deps, nil, WithShutdownTimeout(3*time.Second), nil)
	require.NoError(t, err)
	require.NotNil(t, server3)
	require.Equal(t, 3*time.Second, server3.shutdownTimeout)
}
