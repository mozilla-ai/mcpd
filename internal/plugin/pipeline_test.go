package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
)

// mockPlugin implements the Plugin interface for testing.
type mockPlugin struct {
	capabilities []config.Flow
	healthErr    error
	readyErr     error
	requestResp  *HTTPResponse
	requestErr   error
	responseResp *HTTPResponse
	responseErr  error
	stopErr      error
}

// testContentPlugin is a mock content plugin that records the state it was given and returns a modification.
type testContentPlugin struct {
	// seenRequestBodies records the request body passed to each HandleRequest call, in call order.
	seenRequestBodies []string

	// seenRequestPaths records the request path passed to each HandleRequest call, in call order.
	seenRequestPaths []string

	// seenResponseBodies records the response body passed to each HandleResponse call, in call order.
	seenResponseBodies []string

	// rewriteMethod is returned as the modified request method when it is not empty.
	rewriteMethod string

	// rewritePath is returned as the modified request path when it is not empty.
	rewritePath string

	// rewriteRequestBody is returned as the modified request body when it is not empty.
	rewriteRequestBody string

	// rewriteRequestHeaders is returned as the modified request headers when it is not nil.
	rewriteRequestHeaders http.Header

	// rewriteResponseBody is returned as the modified response body when it is not empty.
	rewriteResponseBody string

	// rewriteResponseHeaders is returned as the modified response headers when it is not nil.
	rewriteResponseHeaders http.Header

	// rewriteResponseStatus is returned as the modified response status when it is not zero.
	rewriteResponseStatus int32

	// requestChange is stated as the plugin's change on the request flow when it is not nil, as a
	// plugin built against the current contract states one.
	requestChange *Change

	// responseChange is stated as the plugin's change on the response flow when it is not nil.
	responseChange *Change
}

// testTrackingPlugin is a mock that calls callbacks to track execution.
type testTrackingPlugin struct {
	capabilities []config.Flow
	onRequest    func()
	onResponse   func()
}

func (m *mockPlugin) Capabilities(ctx context.Context) ([]config.Flow, error) {
	return m.capabilities, nil
}

func (m *mockPlugin) CheckHealth(ctx context.Context) error {
	return m.healthErr
}

func (m *mockPlugin) CheckReady(ctx context.Context) error {
	return m.readyErr
}

func (m *mockPlugin) HandleRequest(ctx context.Context, req *HTTPRequest) (*HTTPResponse, error) {
	if m.requestErr != nil {
		return nil, m.requestErr
	}
	return m.requestResp, nil
}

func (m *mockPlugin) HandleResponse(ctx context.Context, resp *HTTPResponse) (*HTTPResponse, error) {
	if m.responseErr != nil {
		return nil, m.responseErr
	}
	return m.responseResp, nil
}

func (m *mockPlugin) Stop(ctx context.Context) error {
	return m.stopErr
}

func (c *testContentPlugin) Capabilities(ctx context.Context) ([]config.Flow, error) {
	return []config.Flow{config.FlowRequest, config.FlowResponse}, nil
}

func (c *testContentPlugin) CheckHealth(ctx context.Context) error {
	return nil
}

func (c *testContentPlugin) CheckReady(ctx context.Context) error {
	return nil
}

func (c *testContentPlugin) HandleRequest(ctx context.Context, req *HTTPRequest) (*HTTPResponse, error) {
	c.seenRequestBodies = append(c.seenRequestBodies, string(req.Body))
	c.seenRequestPaths = append(c.seenRequestPaths, req.Path)

	resp := &HTTPResponse{Continue: true, Change: c.requestChange}
	if c.rewriteMethod == "" && c.rewritePath == "" && c.rewriteRequestBody == "" &&
		c.rewriteRequestHeaders == nil {
		return resp, nil
	}

	mod := &HTTPRequest{
		Method:  req.Method,
		Path:    req.Path,
		Headers: req.Headers,
		Body:    req.Body,
	}
	if c.rewriteMethod != "" {
		mod.Method = c.rewriteMethod
	}
	if c.rewritePath != "" {
		mod.Path = c.rewritePath
	}
	if c.rewriteRequestBody != "" {
		mod.Body = []byte(c.rewriteRequestBody)
	}
	if c.rewriteRequestHeaders != nil {
		mod.Headers = c.rewriteRequestHeaders
	}
	resp.ModifiedRequest = mod

	return resp, nil
}

func (c *testContentPlugin) HandleResponse(ctx context.Context, resp *HTTPResponse) (*HTTPResponse, error) {
	c.seenResponseBodies = append(c.seenResponseBodies, string(resp.Body))

	out := &HTTPResponse{Continue: true, Change: c.responseChange}
	if c.rewriteResponseStatus != 0 {
		out.StatusCode = c.rewriteResponseStatus
	}
	if c.rewriteResponseBody != "" {
		out.Body = []byte(c.rewriteResponseBody)
	}
	if c.rewriteResponseHeaders != nil {
		out.Headers = c.rewriteResponseHeaders
	}

	return out, nil
}

func (c *testContentPlugin) Stop(ctx context.Context) error {
	return nil
}

func (t *testTrackingPlugin) Capabilities(ctx context.Context) ([]config.Flow, error) {
	return t.capabilities, nil
}

func (t *testTrackingPlugin) CheckHealth(ctx context.Context) error {
	return nil
}

func (t *testTrackingPlugin) CheckReady(ctx context.Context) error {
	return nil
}

func (t *testTrackingPlugin) HandleRequest(ctx context.Context, req *HTTPRequest) (*HTTPResponse, error) {
	if t.onRequest != nil {
		t.onRequest()
	}
	return &HTTPResponse{Continue: true}, nil
}

func (t *testTrackingPlugin) HandleResponse(ctx context.Context, resp *HTTPResponse) (*HTTPResponse, error) {
	if t.onResponse != nil {
		t.onResponse()
	}
	return &HTTPResponse{Continue: true}, nil
}

func (t *testTrackingPlugin) Stop(ctx context.Context) error {
	return nil
}

// newTestContentInstance returns a content plugin instance configured for the request and response flows.
func newTestContentInstance(name string, plugin Plugin) *Instance {
	inst := &Instance{
		Plugin: plugin,
		name:   name,
	}
	inst.SetFlows(map[config.Flow]struct{}{
		config.FlowRequest:  {},
		config.FlowResponse: {},
	})

	return inst
}

// newTestLogger returns a logger that writes warnings and above to buf.
func newTestLogger(buf *bytes.Buffer) hclog.Logger {
	return hclog.New(&hclog.LoggerOptions{
		Level:  hclog.Warn,
		Output: buf,
	})
}

// newTestLoggingPipeline returns a pipeline logging to buf, with plugins registered under category.
func newTestLoggingPipeline(
	t *testing.T,
	buf *bytes.Buffer,
	category config.Category,
	plugins ...*testContentPlugin,
) *pipeline {
	t.Helper()

	p := newPipeline(newTestLogger(buf))
	for i, plugin := range plugins {
		err := p.Register(category, newTestContentInstance(fmt.Sprintf("test-%d", i), plugin))
		require.NoError(t, err)
	}

	return p
}

// newTestContentPipeline returns a pipeline with the given content plugins registered in call order.
func newTestContentPipeline(t *testing.T, plugins ...*testContentPlugin) *pipeline {
	t.Helper()

	p := newPipeline(hclog.NewNullLogger())
	for i, plugin := range plugins {
		err := p.Register(config.CategoryContent, newTestContentInstance(fmt.Sprintf("content-%d", i), plugin))
		require.NoError(t, err)
	}

	return p
}

func TestPipeline_CategoryOrdering(t *testing.T) {
	t.Parallel()

	var executionOrder []string
	var mu sync.Mutex

	// Create a tracking plugin that appends to executionOrder when executed.
	createTrackingPlugin := func(name string, flow config.Flow) *Instance {
		instance := &Instance{
			Plugin: &testTrackingPlugin{
				capabilities: []config.Flow{flow},
				onRequest: func() {
					mu.Lock()
					executionOrder = append(executionOrder, name)
					mu.Unlock()
				},
			},
			name: name,
		}
		instance.SetFlows(map[config.Flow]struct{}{flow: {}})
		return instance
	}

	pipeline := newPipeline(hclog.NewNullLogger())

	// Register plugins in all 7 categories.
	categories := []config.Category{
		config.CategoryAuthentication,
		config.CategoryAuthorization,
		config.CategoryRateLimiting,
		config.CategoryValidation,
		config.CategoryContent,
		config.CategoryAudit,
		config.CategoryObservability,
	}

	for _, category := range categories {
		plugin := createTrackingPlugin(string(category), config.FlowRequest)
		err := pipeline.Register(category, plugin)
		require.NoError(t, err)
	}

	// Execute pipeline.
	_, err := pipeline.HandleRequest(context.Background(), &HTTPRequest{
		Method: "GET",
		Path:   "/test",
	})
	require.NoError(t, err)

	// Verify execution order matches category order.
	require.Len(t, executionOrder, len(categories))

	// Map execution order to expected category order from the source of truth.
	expected := config.OrderedCategories()
	for i, categoryName := range executionOrder {
		expectedCategory := expected[i]
		require.Equal(t, string(expectedCategory), categoryName,
			"plugin at position %d should be from category %s", i, expectedCategory)
	}
}

func TestPipeline_FilterByFlow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		instances   []*Instance
		flow        config.Flow
		expectCount int
		expectError bool
	}{
		{
			name: "all plugins support request flow",
			instances: func() []*Instance {
				inst1 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
					},
					name: "plugin-1",
				}
				inst1.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})

				inst2 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest, config.FlowResponse},
					},
					name: "plugin-2",
				}
				inst2.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}, config.FlowResponse: {}})

				return []*Instance{inst1, inst2}
			}(),
			flow:        config.FlowRequest,
			expectCount: 2,
			expectError: false,
		},
		{
			name: "only some plugins support response flow",
			instances: func() []*Instance {
				inst1 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
					},
					name: "plugin-1",
				}
				inst1.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})

				inst2 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowResponse},
					},
					name: "plugin-2",
				}
				inst2.SetFlows(map[config.Flow]struct{}{config.FlowResponse: {}})

				return []*Instance{inst1, inst2}
			}(),
			flow:        config.FlowResponse,
			expectCount: 1,
			expectError: false,
		},
		{
			name: "no plugins support flow",
			instances: func() []*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
					},
					name: "plugin-1",
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return []*Instance{inst}
			}(),
			flow:        config.FlowResponse,
			expectCount: 0,
			expectError: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pipeline := newPipeline(hclog.NewNullLogger())
			filtered, err := pipeline.filterByFlow(context.Background(), tc.instances, tc.flow)

			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Len(t, filtered, tc.expectCount)
			}
		})
	}
}

func TestPipeline_HandleRequest_ChainsContentModifications(t *testing.T) {
	t.Parallel()

	first := &testContentPlugin{rewriteRequestBody: "first"}
	second := &testContentPlugin{rewriteRequestBody: "second"}
	p := newTestContentPipeline(t, first, second)

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodPost,
		Path:   "/original",
		Body:   []byte("upstream"),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	require.Equal(t, []string{"upstream"}, first.seenRequestBodies)
	require.Equal(t, []string{"first"}, second.seenRequestBodies)

	require.NotNil(t, resp.ModifiedRequest)
	require.Equal(t, []byte("second"), resp.ModifiedRequest.Body)

	// Every plugin sees the method and path the client sent, so the audit trail matches what mcpd served.
	require.Equal(t, []string{"/original"}, first.seenRequestPaths)
	require.Equal(t, []string{"/original"}, second.seenRequestPaths)
	require.Equal(t, http.MethodPost, resp.ModifiedRequest.Method)
	require.Equal(t, "/original", resp.ModifiedRequest.Path)
}

func TestPipeline_HandleRequest_DeliversContentModification(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{
		rewritePath:           "/rewritten",
		rewriteRequestBody:    `{"modified":true}`,
		rewriteRequestHeaders: http.Header{"X-Added": {"yes"}},
	}
	p := newTestContentPipeline(t, content)

	req := &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/original",
		Headers: http.Header{"Authorization": {"Bearer original"}},
		Body:    []byte(`{"original":true}`),
	}

	resp, err := p.HandleRequest(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Continue)

	require.NotNil(t, resp.ModifiedRequest)
	require.JSONEq(t, `{"modified":true}`, string(resp.ModifiedRequest.Body))
	require.Equal(t, "yes", resp.ModifiedRequest.Headers.Get("X-Added"))

	// A header the plugin left alone survives, and the path it asked to rewrite does not change.
	require.Equal(t, "Bearer original", resp.ModifiedRequest.Headers.Get("Authorization"))
	require.Equal(t, "/original", resp.ModifiedRequest.Path)
	require.Equal(t, http.MethodPost, resp.ModifiedRequest.Method)
}

func TestPipeline_HandleRequest_LogsIgnoredMethodAndPath(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{
		rewriteMethod: http.MethodDelete,
		rewritePath:   "/admin",
	}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	_, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/servers",
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring request method set by plugin")
	require.Contains(t, logged, http.MethodDelete)
	require.Contains(t, logged, "ignoring request path set by plugin")
	require.Contains(t, logged, "/admin")
}

func TestPipeline_HandleRequest_LogsModificationFromNonModifyingCategory(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{rewriteRequestBody: "rewritten"}
	p := newTestLoggingPipeline(t, &buf, config.CategoryAuthentication, content)

	_, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/servers",
		Body:   []byte("original"),
	})
	require.NoError(t, err)

	require.Contains(t, buf.String(), "ignoring request modification from a category that may not modify")
}

// TestPipeline_HandleRequest_LogsNothingWhenNothingIsDropped guards against a log line on every request.
func TestPipeline_HandleRequest_LogsNothingWhenNothingIsDropped(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{rewriteRequestBody: "redacted"}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	_, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/servers",
		Headers: http.Header{"X-Request-Id": {"abc"}},
		Body:    []byte("original"),
	})
	require.NoError(t, err)

	require.Empty(t, buf.String())
}

// TestPipeline_HandleRequest_LogsReservedHeaderNameNotValue pins the rule that a reserved header's value
// never reaches the log, because the value may be a credential.
func TestPipeline_HandleRequest_LogsReservedHeaderNameNotValue(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{
		rewriteRequestHeaders: http.Header{"Proxy-Authorization": {"Bearer super-secret-value"}},
	}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	_, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/servers",
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring reserved request headers set by plugin")
	require.Contains(t, logged, "Proxy-Authorization")
	require.NotContains(t, logged, "super-secret-value")
}

func TestPipeline_HandleRequest_Parallel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		plugins        []*Instance
		request        *HTTPRequest
		expectError    bool
		expectContinue bool
	}{
		{
			name: "all plugins pass",
			plugins: func() []*Instance {
				inst1 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp:  &HTTPResponse{Continue: true},
					},
					name: "obs-plugin-1",
				}
				inst1.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})

				inst2 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp:  &HTTPResponse{Continue: true},
					},
					name: "obs-plugin-2",
				}
				inst2.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})

				return []*Instance{inst1, inst2}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: true,
		},
		{
			name: "optional plugin rejects but ignored in observability",
			plugins: func() []*Instance {
				inst1 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp:  &HTTPResponse{Continue: true},
					},
					name: "obs-plugin-1",
				}
				inst1.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})

				inst2 := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp: &HTTPResponse{
							Continue:   false,
							StatusCode: 429,
						},
					},
					name:     "obs-plugin-2",
					required: false,
				}
				inst2.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})

				return []*Instance{inst1, inst2}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: true,
		},
		{
			name: "required plugin rejects in observability",
			plugins: func() []*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp: &HTTPResponse{
							Continue:   false,
							StatusCode: 429,
						},
					},
					name:     "obs-plugin-required",
					required: true,
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return []*Instance{inst}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: false,
		},
		{
			name: "required plugin fails",
			plugins: func() []*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestErr:   errors.New("plugin error"),
					},
					name:     "obs-plugin-1",
					required: true,
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return []*Instance{inst}
			}(),
			request:     &HTTPRequest{Method: "GET", Path: "/test"},
			expectError: true,
		},
		{
			name: "optional plugin fails",
			plugins: func() []*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestErr:   errors.New("plugin error"),
					},
					name:     "obs-plugin-1",
					required: false,
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return []*Instance{inst}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pipeline := newPipeline(hclog.NewNullLogger())
			for _, instance := range tc.plugins {
				err := pipeline.Register(config.CategoryObservability, instance)
				require.NoError(t, err)
			}

			resp, err := pipeline.HandleRequest(context.Background(), tc.request)

			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.Equal(t, tc.expectContinue, resp.Continue)
			}
		})
	}
}

func TestPipeline_HandleRequest_Serial(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		plugins        map[config.Category][]*Instance
		request        *HTTPRequest
		expectError    bool
		expectContinue bool
		expectStatus   int32
	}{
		{
			name: "all plugins pass",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp:  &HTTPResponse{Continue: true},
					},
					name: "auth-plugin",
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return map[config.Category][]*Instance{
					config.CategoryAuthentication: {inst},
				}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: true,
		},
		{
			name: "plugin stops pipeline",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp: &HTTPResponse{
							Continue:   false,
							StatusCode: 401,
							Body:       []byte("Unauthorized"),
						},
					},
					name: "auth-plugin",
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return map[config.Category][]*Instance{
					config.CategoryAuthentication: {inst},
				}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: false,
			expectStatus:   401,
		},
		{
			name: "required plugin fails",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestErr:   errors.New("plugin error"),
					},
					name:     "auth-plugin",
					required: true,
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return map[config.Category][]*Instance{
					config.CategoryAuthentication: {inst},
				}
			}(),
			request:     &HTTPRequest{Method: "GET", Path: "/test"},
			expectError: true,
		},
		{
			name: "optional plugin fails",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestErr:   errors.New("plugin error"),
					},
					name:     "auth-plugin",
					required: false,
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return map[config.Category][]*Instance{
					config.CategoryAuthentication: {inst},
				}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: true,
		},
		{
			name: "content modification",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowRequest},
						requestResp: &HTTPResponse{
							Continue: true,
							ModifiedRequest: &HTTPRequest{
								Method:  "POST",
								Path:    "/modified",
								Headers: http.Header{"X-Modified": {"true"}},
							},
						},
					},
					name: "content-plugin",
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
				return map[config.Category][]*Instance{
					config.CategoryContent: {inst},
				}
			}(),
			request:        &HTTPRequest{Method: "GET", Path: "/test"},
			expectError:    false,
			expectContinue: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pipeline := newPipeline(hclog.NewNullLogger())
			for category, instances := range tc.plugins {
				for _, instance := range instances {
					err := pipeline.Register(category, instance)
					require.NoError(t, err)
				}
			}

			resp, err := pipeline.HandleRequest(context.Background(), tc.request)

			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.Equal(t, tc.expectContinue, resp.Continue)
				if !tc.expectContinue {
					require.Equal(t, tc.expectStatus, resp.StatusCode)
				}
			}
		})
	}
}

func TestPipeline_HandleRequest_UnmodifiedRequestReportsNoModification(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{Path: "/original"})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Continue)
	require.Nil(t, resp.ModifiedRequest)
}

func TestPipeline_HandleResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		plugins        map[config.Category][]*Instance
		response       *HTTPResponse
		expectError    bool
		expectContinue bool
		expectStatus   int32
	}{
		{
			name: "all plugins pass",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowResponse},
						responseResp: &HTTPResponse{
							Continue:   true,
							StatusCode: 200,
						},
					},
					name: "audit-plugin",
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowResponse: {}})
				return map[config.Category][]*Instance{
					config.CategoryAudit: {inst},
				}
			}(),
			response: &HTTPResponse{
				Continue:   true,
				StatusCode: 200,
				Body:       []byte("OK"),
			},
			expectError:    false,
			expectContinue: true,
			expectStatus:   200,
		},
		{
			name: "plugin stops pipeline",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowResponse},
						responseResp: &HTTPResponse{
							Continue:   false,
							StatusCode: 500,
						},
					},
					name: "audit-plugin",
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowResponse: {}})
				return map[config.Category][]*Instance{
					config.CategoryAudit: {inst},
				}
			}(),
			response: &HTTPResponse{
				Continue:   true,
				StatusCode: 200,
			},
			expectError:    false,
			expectContinue: false,
			expectStatus:   500,
		},
		{
			name: "required plugin fails",
			plugins: func() map[config.Category][]*Instance {
				inst := &Instance{
					Plugin: &mockPlugin{
						capabilities: []config.Flow{config.FlowResponse},
						responseErr:  errors.New("plugin error"),
					},
					name:     "audit-plugin",
					required: true,
				}
				inst.SetFlows(map[config.Flow]struct{}{config.FlowResponse: {}})
				return map[config.Category][]*Instance{
					config.CategoryAudit: {inst},
				}
			}(),
			response: &HTTPResponse{
				Continue:   true,
				StatusCode: 200,
			},
			expectError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pipeline := newPipeline(hclog.NewNullLogger())
			for category, instances := range tc.plugins {
				for _, instance := range instances {
					err := pipeline.Register(category, instance)
					require.NoError(t, err)
				}
			}

			resp, err := pipeline.HandleResponse(context.Background(), tc.response)

			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.Equal(t, tc.expectContinue, resp.Continue)
				require.Equal(t, tc.expectStatus, resp.StatusCode)
			}
		})
	}
}

func TestPipeline_HandleResponse_BodyOnlyModificationKeepsUpstreamStatus(t *testing.T) {
	t.Parallel()

	redactor := &testContentPlugin{rewriteResponseBody: `{"token":"[REDACTED]"}`}
	p := newTestContentPipeline(t, redactor)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusServiceUnavailable,
		Headers:    http.Header{"Content-Type": {"application/json"}},
		Body:       []byte(`{"token":"super-secret"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	require.JSONEq(t, `{"token":"[REDACTED]"}`, string(resp.Body))

	// Redacting a body must not turn a 503 into an implicit 200.
	require.Equal(t, int32(http.StatusServiceUnavailable), resp.StatusCode)
	require.Equal(t, http.Header{"Content-Type": {"application/json"}}, resp.Headers)
}

func TestPipeline_HandleResponse_ChainsContentModifications(t *testing.T) {
	t.Parallel()

	first := &testContentPlugin{rewriteResponseBody: "first"}
	second := &testContentPlugin{rewriteResponseBody: "second"}
	p := newTestContentPipeline(t, first, second)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("upstream"),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	require.Equal(t, []string{"upstream"}, first.seenResponseBodies)
	require.Equal(t, []string{"first"}, second.seenResponseBodies)

	require.Equal(t, []byte("second"), resp.Body)
	require.Equal(t, int32(http.StatusOK), resp.StatusCode)
}

func TestPipeline_HandleResponse_ContinuingPluginCannotChangeStatus(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{
		rewriteResponseStatus: http.StatusOK,
		rewriteResponseBody:   `{"redacted":true}`,
	}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusServiceUnavailable,
		Body:       []byte(`{"token":"super-secret"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	// A plugin that continues the pipeline must not report an upstream failure as success.
	require.Equal(t, int32(http.StatusServiceUnavailable), resp.StatusCode)
	require.JSONEq(t, `{"redacted":true}`, string(resp.Body))
}

func TestPipeline_HandleResponse_ContinuingPluginCannotSetReservedHeader(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{
		rewriteResponseHeaders: http.Header{
			"access-control-allow-origin": {"*"},
			"Mcpd-Error-Type":             {"pipeline_request_failure"},
			"Transfer-Encoding":           {"chunked"},
			"X-Scanned":                   {"yes"},
		},
	}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Access-Control-Allow-Origin": {"https://allowed.example"}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	// A plugin may add its own header.
	require.Equal(t, "yes", resp.Headers.Get("X-Scanned"))

	// A plugin must not overrule the operator's CORS policy, mcpd's protocol header, or message framing.
	require.Equal(t, "https://allowed.example", resp.Headers.Get("Access-Control-Allow-Origin"))
	require.NotContains(t, resp.Headers, "access-control-allow-origin")
	require.NotContains(t, resp.Headers, "Mcpd-Error-Type")
	require.NotContains(t, resp.Headers, "Transfer-Encoding")
}

func TestPipeline_HandleResponse_DeliversContentModification(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{
		rewriteResponseBody:    "modified",
		rewriteResponseHeaders: http.Header{"X-Scanned": {"yes"}},
	}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("upstream"),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Continue)
	require.Equal(t, []byte("modified"), resp.Body)
	require.Equal(t, "yes", resp.Headers.Get("X-Scanned"))
	require.Equal(t, int32(http.StatusOK), resp.StatusCode)
}

func TestPipeline_HandleResponse_HeaderOnlyModificationKeepsUpstreamBody(t *testing.T) {
	t.Parallel()

	tagger := &testContentPlugin{rewriteResponseHeaders: http.Header{"X-Scanned": {"yes"}}}
	p := newTestContentPipeline(t, tagger)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusTeapot,
		Headers:    http.Header{"Content-Type": {"application/json"}},
		Body:       []byte(`{"tools":[]}`),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	require.Equal(t, "yes", resp.Headers.Get("X-Scanned"))

	// Adding a header must not discard the upstream status, body or other headers.
	require.Equal(t, int32(http.StatusTeapot), resp.StatusCode)
	require.JSONEq(t, `{"tools":[]}`, string(resp.Body))
	require.Equal(t, "application/json", resp.Headers.Get("Content-Type"))
}

func TestPipeline_HandleResponse_LogsIgnoredStatusCode(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{rewriteResponseStatus: http.StatusServiceUnavailable}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	_, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("upstream"),
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring status code set by a plugin that continues the pipeline")
	require.Contains(t, logged, "503")
}

// TestPipeline_HandleResponse_LogsNothingWhenStatusIsEchoed guards against warning a redaction plugin that
// correctly echoes the upstream status alongside the body it rewrote.
func TestPipeline_HandleResponse_LogsNothingWhenStatusIsEchoed(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{
		rewriteResponseBody:   "redacted",
		rewriteResponseStatus: http.StatusOK,
	}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	_, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("upstream"),
	})
	require.NoError(t, err)

	require.Empty(t, buf.String())
}

// TestPipeline_HandleResponse_LogsReservedHeaderNameNotValue pins the rule that a reserved header's value
// never reaches the log, because the value may be a credential.
func TestPipeline_HandleResponse_LogsReservedHeaderNameNotValue(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{
		rewriteResponseHeaders: http.Header{"Proxy-Authenticate": {"Basic realm=super-secret-value"}},
	}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	_, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("upstream"),
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring reserved response headers set by plugin")
	require.Contains(t, logged, "Proxy-Authenticate")
	require.NotContains(t, logged, "super-secret-value")
}

func TestPipeline_HandleResponse_PassingContentPluginKeepsUpstreamResponse(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusTeapot,
		Headers:    http.Header{"Content-Type": {"application/json"}},
		Body:       []byte(`{"tools":[]}`),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.Continue)
	require.Equal(t, int32(http.StatusTeapot), resp.StatusCode)
	require.Equal(t, http.Header{"Content-Type": {"application/json"}}, resp.Headers)
	require.Equal(t, []byte(`{"tools":[]}`), resp.Body)
}

func TestPipeline_HandleResponse_RejectingPluginReportsItsOwnStatus(t *testing.T) {
	t.Parallel()

	inst := &Instance{
		Plugin: &mockPlugin{
			capabilities: []config.Flow{config.FlowResponse},
			responseResp: &HTTPResponse{
				Continue:   false,
				StatusCode: http.StatusForbidden,
				Body:       []byte("refused"),
			},
		},
		name: "content-rejector",
	}
	inst.SetFlows(map[config.Flow]struct{}{config.FlowResponse: {}})

	p := newPipeline(hclog.NewNullLogger())
	require.NoError(t, p.Register(config.CategoryContent, inst))

	resp, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("upstream"),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	// Stopping the pipeline is how a plugin chooses the status code.
	require.False(t, resp.Continue)
	require.Equal(t, int32(http.StatusForbidden), resp.StatusCode)
	require.Equal(t, []byte("refused"), resp.Body)
}

func TestPipeline_NewPipeline(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	pipeline := newPipeline(logger)

	require.NotNil(t, pipeline)
	require.NotNil(t, pipeline.logger)
	require.NotNil(t, pipeline.plugins)
	require.Empty(t, pipeline.plugins)
}

func TestPipeline_Register(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		category    config.Category
		instance    *Instance
		expectError bool
	}{
		{
			name:     "valid authentication plugin",
			category: config.CategoryAuthentication,
			instance: &Instance{
				Plugin: &mockPlugin{capabilities: []config.Flow{config.FlowRequest}},
				name:   "test-auth",
			},
			expectError: false,
		},
		{
			name:     "valid observability plugin",
			category: config.CategoryObservability,
			instance: &Instance{
				Plugin: &mockPlugin{capabilities: []config.Flow{config.FlowRequest, config.FlowResponse}},
				name:   "test-observability",
			},
			expectError: false,
		},
		{
			name:        "nil instance",
			category:    config.CategoryAuthentication,
			instance:    nil,
			expectError: true,
		},
		{
			name:     "invalid category",
			category: config.Category("invalid"),
			instance: &Instance{
				Plugin: &mockPlugin{capabilities: []config.Flow{config.FlowRequest}},
				name:   "test-plugin",
			},
			expectError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pipeline := newPipeline(hclog.NewNullLogger())
			err := pipeline.Register(tc.category, tc.instance)

			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Len(t, pipeline.plugins[tc.category], 1)
			}
		})
	}
}

func TestPipeline_Shutdown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		plugins     map[config.Category][]*Instance
		expectError bool
	}{
		{
			name: "all plugins stop successfully",
			plugins: map[config.Category][]*Instance{
				config.CategoryAuthentication: {
					{
						Plugin: &mockPlugin{},
						name:   "auth-plugin",
					},
				},
				config.CategoryObservability: {
					{
						Plugin: &mockPlugin{},
						name:   "obs-plugin",
					},
				},
			},
			expectError: false,
		},
		{
			name: "plugin stop fails",
			plugins: map[config.Category][]*Instance{
				config.CategoryAuthentication: {
					{
						Plugin: &mockPlugin{
							stopErr: errors.New("stop failed"),
						},
						name: "auth-plugin",
					},
				},
			},
			expectError: true,
		},
		{
			name:        "no plugins",
			plugins:     map[config.Category][]*Instance{},
			expectError: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pipeline := newPipeline(hclog.NewNullLogger())
			for category, instances := range tc.plugins {
				for _, instance := range instances {
					err := pipeline.Register(category, instance)
					require.NoError(t, err)
				}
			}

			err := pipeline.Shutdown(context.Background())

			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Empty(t, pipeline.plugins)
			}
		})
	}
}

// TestPipeline_LogsAStoppingPluginsReservedHeaderNameNotValue pins the rule that a reserved header's
// value never reaches the log, because the value may be a credential.
func TestPipeline_LogsAStoppingPluginsReservedHeaderNameNotValue(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	p := newPipeline(newTestLogger(&buf))

	inst := &Instance{
		Plugin: &mockPlugin{
			capabilities: []config.Flow{config.FlowRequest},
			requestResp: &HTTPResponse{
				Continue:   false,
				StatusCode: http.StatusForbidden,
				Headers:    http.Header{"Proxy-Authenticate": {"Basic realm=super-secret-value"}},
			},
		},
		name: "gatekeeper",
	}
	inst.SetFlows(map[config.Flow]struct{}{config.FlowRequest: {}})
	require.NoError(t, p.Register(config.CategoryAuthorization, inst))

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/original",
	})
	require.NoError(t, err)
	require.False(t, resp.Continue)

	logged := buf.String()
	require.Contains(t, logged, "ignoring reserved response headers set by plugin")
	require.Contains(t, logged, "gatekeeper")
	require.Contains(t, logged, "Proxy-Authenticate")
	require.NotContains(t, logged, "super-secret-value")
}

// TestPipeline_HandleRequest_AppliesAStatedChange pins that a change a plugin states is applied to the
// request the handler receives, which is how a plugin built against the current contract edits.
func TestPipeline_HandleRequest_AppliesAStatedChange(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{requestChange: &Change{
		SetHeaders: http.Header{"X-Added": {"yes", "also"}},
		Body:       []byte(`{"stated":true}`),
	}}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/servers",
		Headers: http.Header{"X-Kept": {"same"}},
		Body:    []byte("original"),
	})
	require.NoError(t, err)

	require.NotNil(t, resp.ModifiedRequest)
	require.Equal(t, []byte(`{"stated":true}`), resp.ModifiedRequest.Body)
	require.Equal(t, []string{"yes", "also"}, resp.ModifiedRequest.Headers.Values("X-Added"))
	require.Equal(t, "same", resp.ModifiedRequest.Headers.Get("X-Kept"))
}

// TestPipeline_HandleRequest_AStatedChangeClearsTheBody pins that a plugin can empty a request body,
// which the whole modified request it used to return could not express.
func TestPipeline_HandleRequest_AStatedChangeClearsTheBody(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{requestChange: &Change{Body: []byte{}}}
	p := newTestContentPipeline(t, content)

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodPost,
		Path:   "/servers",
		Body:   []byte("original"),
	})
	require.NoError(t, err)

	require.NotNil(t, resp.ModifiedRequest)
	require.Empty(t, resp.ModifiedRequest.Body)
}

// TestPipeline_HandleRequest_LogsADeclinedHeaderRemoval pins that mcpd tells a plugin author it does
// not remove a header, rather than accepting the change and dropping it.
func TestPipeline_HandleRequest_LogsADeclinedHeaderRemoval(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{requestChange: &Change{RemoveHeaders: []string{"authorization"}}}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodGet,
		Path:    "/servers",
		Headers: http.Header{"Authorization": {"Bearer secret-value"}},
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring request headers a plugin asked to remove")
	require.Contains(t, logged, "Authorization")
	require.NotContains(t, logged, "secret-value")

	require.Nil(t, resp.ModifiedRequest, "a removal mcpd declines is not a modification")
}

// TestPipeline_HandleRequest_SkipsAReservedHeaderInAStatedChange pins that the reserved set holds for
// a stated change, not only for a whole modified request.
func TestPipeline_HandleRequest_SkipsAReservedHeaderInAStatedChange(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{requestChange: &Change{
		SetHeaders: http.Header{"Proxy-Authorization": {"Bearer super-secret-value"}},
	}}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	resp, err := p.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/servers",
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring reserved request headers set by plugin")
	require.Contains(t, logged, "Proxy-Authorization")
	require.NotContains(t, logged, "super-secret-value")

	require.Empty(t, resp.ModifiedRequest.Headers.Get("Proxy-Authorization"))
}

// TestPipeline_HandleResponse_AppliesAStatedChange pins that a change a plugin states on the response
// flow is applied to the response the client receives.
func TestPipeline_HandleResponse_AppliesAStatedChange(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{responseChange: &Change{
		SetHeaders: http.Header{"Set-Cookie": {"a=1", "b=2"}},
		Body:       []byte("redacted"),
	}}
	p := newTestContentPipeline(t, content)

	result, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"X-Kept": {"same"}},
		Body:       []byte("original"),
	})
	require.NoError(t, err)

	require.Equal(t, []byte("redacted"), result.Body)
	require.Equal(t, []string{"a=1", "b=2"}, result.Headers.Values("Set-Cookie"))
	require.Equal(t, "same", result.Headers.Get("X-Kept"))
	require.Equal(t, int32(http.StatusOK), result.StatusCode)
}

// TestPipeline_HandleResponse_AStatedChangeClearsTheBody pins that a plugin can empty a response body.
func TestPipeline_HandleResponse_AStatedChangeClearsTheBody(t *testing.T) {
	t.Parallel()

	content := &testContentPlugin{responseChange: &Change{Body: []byte{}}}
	p := newTestContentPipeline(t, content)

	result, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Body:       []byte("original"),
	})
	require.NoError(t, err)

	require.Empty(t, result.Body)
}

// TestPipeline_HandleResponse_LogsADeclinedStatusCodeInAStatedChange pins that mcpd keeps declining a
// status code from a plugin that continues the pipeline, and says so, now that the contract lets a
// plugin state one.
func TestPipeline_HandleResponse_LogsADeclinedStatusCodeInAStatedChange(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	status := int32(http.StatusServiceUnavailable)
	content := &testContentPlugin{responseChange: &Change{StatusCode: &status}}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	result, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
	})
	require.NoError(t, err)

	require.Contains(t, buf.String(), "ignoring status code set by a plugin that continues the pipeline")
	require.Equal(t, int32(http.StatusOK), result.StatusCode)
}

// TestPipeline_HandleResponse_LogsADeclinedHeaderRemoval pins that mcpd tells a plugin author it does
// not remove a response header, rather than accepting the change and dropping it.
func TestPipeline_HandleResponse_LogsADeclinedHeaderRemoval(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{responseChange: &Change{RemoveHeaders: []string{"set-cookie"}}}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	result, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Set-Cookie": {"session=secret-value"}},
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring response headers a plugin asked to remove")
	require.Contains(t, logged, "Set-Cookie")
	require.NotContains(t, logged, "secret-value")

	require.Equal(t, "session=secret-value", result.Headers.Get("Set-Cookie"))
}

// TestPipeline_HandleResponse_SkipsAReservedHeaderInAStatedChange pins that the reserved set holds for
// a stated change on the response flow.
func TestPipeline_HandleResponse_SkipsAReservedHeaderInAStatedChange(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	content := &testContentPlugin{responseChange: &Change{
		SetHeaders: http.Header{"Transfer-Encoding": {"chunked-super-secret-value"}},
	}}
	p := newTestLoggingPipeline(t, &buf, config.CategoryContent, content)

	result, err := p.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
	})
	require.NoError(t, err)

	logged := buf.String()
	require.Contains(t, logged, "ignoring reserved response headers set by plugin")
	require.Contains(t, logged, "Transfer-Encoding")
	require.NotContains(t, logged, "super-secret-value")

	require.Empty(t, result.Headers.Get("Transfer-Encoding"))
}
