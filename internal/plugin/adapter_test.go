package plugin

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	pluginv1 "github.com/mozilla-ai/mcpd-plugins-sdk-go/pkg/plugins/v1"
)

// stubPluginClient is a PluginClient that records what it was sent and returns a canned result.
// A nil result means the plugin returns a response that changes nothing.
type stubPluginClient struct {
	sentRequest  *pluginv1.HTTPRequest
	sentResponse *pluginv1.HTTPResponse

	// echoRequestHeaders returns the request headers the plugin was given as a modified request.
	echoRequestHeaders bool

	// echoResponseHeaders returns the response headers the plugin was given.
	echoResponseHeaders bool

	// echoSingleValueFieldOnly echoes the headers the plugin was given in the single-value field
	// alone, as a plugin built against the older contract can.
	echoSingleValueFieldOnly bool

	// extraRequestHeaders are added to the modified request the plugin returns.
	extraRequestHeaders map[string]string

	// extraResponseHeaders are added to the response the plugin returns.
	extraResponseHeaders map[string]string

	// rewriteRequestBody is returned as the modified request body when it is not empty.
	rewriteRequestBody string

	// stopWithHeaders is returned as a stopping plugin's own response headers when it is not nil.
	stopWithHeaders map[string]string

	// stopWithHeaderValues is returned as a stopping plugin's own response headers when it is not
	// nil, in both wire fields, as a plugin built against the current contract sets them.
	stopWithHeaderValues map[string][]string

	// requestChange is returned as the change the plugin states for the request flow when it is not
	// nil, as a plugin built against the current contract states one.
	requestChange *pluginv1.RequestChange

	// responseChange is returned as the change the plugin states for the response flow when it is
	// not nil.
	responseChange *pluginv1.ResponseChange
}

// stopResponse returns the response a stopping plugin authors, with its headers in both wire fields
// when stopWithHeaderValues is set.
func (s *stubPluginClient) stopResponse() *pluginv1.HTTPResponse {
	out := &pluginv1.HTTPResponse{
		Continue:   false,
		StatusCode: http.StatusForbidden,
		Headers:    s.stopWithHeaders,
		Body:       []byte("denied"),
	}

	if s.stopWithHeaderValues == nil {
		return out
	}

	out.Headers = make(map[string]string, len(s.stopWithHeaderValues))
	out.HeaderValues = make(map[string]*pluginv1.HeaderValues, len(s.stopWithHeaderValues))

	for name, values := range s.stopWithHeaderValues {
		out.Headers[name] = values[0]
		out.HeaderValues[name] = &pluginv1.HeaderValues{Values: slices.Clone(values)}
	}

	return out
}

// cloneHeaderValues copies the multi-value header field a plugin was sent, so a stub can echo it.
func cloneHeaderValues(in map[string]*pluginv1.HeaderValues) map[string]*pluginv1.HeaderValues {
	if in == nil {
		return nil
	}

	out := make(map[string]*pluginv1.HeaderValues, len(in))
	for name, values := range in {
		out[name] = &pluginv1.HeaderValues{Values: slices.Clone(values.Values)}
	}

	return out
}

func (s *stubPluginClient) Configure(
	_ context.Context,
	_ *pluginv1.PluginConfig,
	_ ...grpc.CallOption,
) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (s *stubPluginClient) Stop(
	_ context.Context,
	_ *emptypb.Empty,
	_ ...grpc.CallOption,
) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (s *stubPluginClient) GetMetadata(
	_ context.Context,
	_ *emptypb.Empty,
	_ ...grpc.CallOption,
) (*pluginv1.Metadata, error) {
	return &pluginv1.Metadata{}, nil
}

func (s *stubPluginClient) GetCapabilities(
	_ context.Context,
	_ *emptypb.Empty,
	_ ...grpc.CallOption,
) (*pluginv1.Capabilities, error) {
	return &pluginv1.Capabilities{
		Flows: []pluginv1.Flow{pluginv1.FlowRequest, pluginv1.FlowResponse},
	}, nil
}

func (s *stubPluginClient) CheckHealth(
	_ context.Context,
	_ *emptypb.Empty,
	_ ...grpc.CallOption,
) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (s *stubPluginClient) CheckReady(
	_ context.Context,
	_ *emptypb.Empty,
	_ ...grpc.CallOption,
) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (s *stubPluginClient) HandleRequest(
	_ context.Context,
	in *pluginv1.HTTPRequest,
	_ ...grpc.CallOption,
) (*pluginv1.HTTPResponse, error) {
	s.sentRequest = in

	if s.stopWithHeaders != nil || s.stopWithHeaderValues != nil {
		return s.stopResponse(), nil
	}

	out := &pluginv1.HTTPResponse{
		Continue:       true,
		RequestChange:  s.requestChange,
		ResponseChange: s.responseChange,
	}
	if !s.echoRequestHeaders && s.extraRequestHeaders == nil && s.rewriteRequestBody == "" {
		return out, nil
	}

	mod := &pluginv1.HTTPRequest{Method: in.Method, Path: in.Path, Body: in.Body}
	if s.rewriteRequestBody != "" {
		mod.Body = []byte(s.rewriteRequestBody)
	}

	mod.Headers = make(map[string]string, len(in.Headers)+len(s.extraRequestHeaders))
	if s.echoRequestHeaders {
		for name, value := range in.Headers {
			mod.Headers[name] = value
		}

		if !s.echoSingleValueFieldOnly {
			mod.HeaderValues = cloneHeaderValues(in.HeaderValues)
		}
	}
	for name, value := range s.extraRequestHeaders {
		mod.Headers[name] = value
		delete(mod.HeaderValues, name)
	}
	//nolint:staticcheck // SA1019: the stub stands for a plugin built against the older contract.
	out.ModifiedRequest = mod

	return out, nil
}

func (s *stubPluginClient) HandleResponse(
	_ context.Context,
	in *pluginv1.HTTPResponse,
	_ ...grpc.CallOption,
) (*pluginv1.HTTPResponse, error) {
	s.sentResponse = in

	if s.stopWithHeaders != nil || s.stopWithHeaderValues != nil {
		return s.stopResponse(), nil
	}

	out := &pluginv1.HTTPResponse{
		Continue:       true,
		RequestChange:  s.requestChange,
		ResponseChange: s.responseChange,
	}
	if !s.echoResponseHeaders && s.extraResponseHeaders == nil {
		return out, nil
	}

	out.Headers = make(map[string]string, len(in.Headers)+len(s.extraResponseHeaders))
	if s.echoResponseHeaders {
		for name, value := range in.Headers {
			out.Headers[name] = value
		}

		if !s.echoSingleValueFieldOnly {
			out.HeaderValues = cloneHeaderValues(in.HeaderValues)
		}
	}
	for name, value := range s.extraResponseHeaders {
		out.Headers[name] = value
		delete(out.HeaderValues, name)
	}

	return out, nil
}

func newTestAdapter(t *testing.T, client *stubPluginClient) *GRPCAdapter {
	t.Helper()

	adapter, err := NewGRPCAdapter(client, time.Second)
	require.NoError(t, err)

	return adapter
}

// TestGRPCAdapter_HandleRequest_SendsEveryHeaderValue pins that a plugin reads every value of a
// repeated header, and that the single-value field still carries the first value for a plugin that
// reads only that field.
func TestGRPCAdapter_HandleRequest_SendsEveryHeaderValue(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{}
	adapter := newTestAdapter(t, client)

	_, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/original",
		Headers: http.Header{"Accept": {"application/json", "text/event-stream"}},
	})
	require.NoError(t, err)

	require.Equal(t, "application/json", client.sentRequest.Headers["Accept"])
	require.Equal(t,
		[]string{"application/json", "text/event-stream"},
		client.sentRequest.HeaderValues["Accept"].GetValues(),
	)
}

// TestGRPCAdapter_HandleResponse_SendsEveryHeaderValue pins the same rule on the response flow, where
// a repeated header such as Set-Cookie is ordinary.
func TestGRPCAdapter_HandleResponse_SendsEveryHeaderValue(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{}
	adapter := newTestAdapter(t, client)

	_, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Set-Cookie": {"a=1", "b=2"}},
	})
	require.NoError(t, err)

	require.Equal(t, "a=1", client.sentResponse.Headers["Set-Cookie"])
	require.Equal(t, []string{"a=1", "b=2"}, client.sentResponse.HeaderValues["Set-Cookie"].GetValues())
}

// TestGRPCAdapter_HandleRequest_EchoedHeaderIsNotAChange pins the rule that a plugin returning the
// headers it was given has asked for no header change.
func TestGRPCAdapter_HandleRequest_EchoedHeaderIsNotAChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{echoRequestHeaders: true, rewriteRequestBody: `{"rewritten":true}`}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/original",
		Headers: http.Header{"Accept": {"application/json", "text/event-stream"}},
	})
	require.NoError(t, err)

	require.Equal(t, []byte(`{"rewritten":true}`), resp.ModifiedRequest.Body)
	require.Empty(t, resp.ModifiedRequest.Headers)
}

// TestGRPCAdapter_HandleRequest_AnEchoFromAnOlderPluginIsNotAChange pins that a plugin which can read
// only the single-value field keeps every value of a repeated header by echoing the one value it reads.
// Reading that echo as a change would replace the header with the single value and drop the rest.
func TestGRPCAdapter_HandleRequest_AnEchoFromAnOlderPluginIsNotAChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{echoRequestHeaders: true, echoSingleValueFieldOnly: true}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/original",
		Headers: http.Header{"Accept": {"application/json", "text/event-stream"}},
	})
	require.NoError(t, err)

	require.NotNil(t, resp.ModifiedRequest)
	require.Empty(t, resp.ModifiedRequest.Headers)
}

// TestGRPCAdapter_HandleRequest_ReportsOnlyAChangedHeader pins that a plugin's real change survives
// alongside the headers it echoed.
func TestGRPCAdapter_HandleRequest_ReportsOnlyAChangedHeader(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{
		echoRequestHeaders:  true,
		extraRequestHeaders: map[string]string{"X-Added": "yes", "Accept": "text/plain"},
	}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/original",
		Headers: http.Header{"Accept": {"application/json"}, "X-Kept": {"same"}},
	})
	require.NoError(t, err)

	require.Equal(t, "yes", resp.ModifiedRequest.Headers.Get("X-Added"))
	require.Equal(t, "text/plain", resp.ModifiedRequest.Headers.Get("Accept"))
	require.Empty(t, resp.ModifiedRequest.Headers.Get("X-Kept"))
}

// TestGRPCAdapter_HandleRequest_StoppingPluginKeepsItsOwnHeaders pins that a plugin which authors a
// response is not treated as echoing a request it was given.
func TestGRPCAdapter_HandleRequest_StoppingPluginKeepsItsOwnHeaders(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{stopWithHeaders: map[string]string{"Retry-After": "30"}}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodGet,
		Path:    "/original",
		Headers: http.Header{"Retry-After": {"30"}},
	})
	require.NoError(t, err)

	require.False(t, resp.Continue)
	require.Equal(t, "30", resp.Headers.Get("Retry-After"))
}

// TestGRPCAdapter_HandleRequest_StoppingPluginKeepsEveryHeaderValue pins that every value a stopping
// plugin sets reaches the host, so a plugin that authors two cookies does not lose one.
func TestGRPCAdapter_HandleRequest_StoppingPluginKeepsEveryHeaderValue(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{stopWithHeaderValues: map[string][]string{"Set-Cookie": {"a=1", "b=2"}}}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/original",
	})
	require.NoError(t, err)

	require.False(t, resp.Continue)
	require.Equal(t, []string{"a=1", "b=2"}, resp.Headers.Values("Set-Cookie"))
}

// TestGRPCAdapter_HandleResponse_StoppingPluginKeepsEveryHeaderValue pins the same rule on the
// response flow.
func TestGRPCAdapter_HandleResponse_StoppingPluginKeepsEveryHeaderValue(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{stopWithHeaderValues: map[string][]string{"Set-Cookie": {"a=1", "b=2"}}}
	adapter := newTestAdapter(t, client)

	result, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
	})
	require.NoError(t, err)

	require.False(t, result.Continue)
	require.Equal(t, []string{"a=1", "b=2"}, result.Headers.Values("Set-Cookie"))
}

// TestGRPCAdapter_HandleResponse_EchoedHeaderIsNotAChange pins the echo rule on the response flow.
func TestGRPCAdapter_HandleResponse_EchoedHeaderIsNotAChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{echoResponseHeaders: true}
	adapter := newTestAdapter(t, client)

	result, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Length": {"3"}, "Set-Cookie": {"a=1", "b=2"}},
	})
	require.NoError(t, err)

	require.Empty(t, result.Headers)
}

// TestGRPCAdapter_HandleResponse_AnEchoFromAnOlderPluginIsNotAChange pins that a plugin which can read
// only the single-value field keeps every value of a repeated header by echoing the one value it reads.
// Reading that echo as a change would replace the header with the single value and drop the rest.
func TestGRPCAdapter_HandleResponse_AnEchoFromAnOlderPluginIsNotAChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{echoResponseHeaders: true, echoSingleValueFieldOnly: true}
	adapter := newTestAdapter(t, client)

	result, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Length": {"3"}, "Set-Cookie": {"a=1", "b=2"}},
	})
	require.NoError(t, err)

	require.Empty(t, result.Headers)
}

// TestGRPCAdapter_HandleResponse_StoppingPluginKeepsItsOwnHeaders pins that a plugin which authors a
// response keeps the headers it set, rather than having them read as an echo.
func TestGRPCAdapter_HandleResponse_StoppingPluginKeepsItsOwnHeaders(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{stopWithHeaders: map[string]string{"Content-Type": "text/plain"}}
	adapter := newTestAdapter(t, client)

	result, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": {"text/plain"}},
	})
	require.NoError(t, err)

	require.False(t, result.Continue)
	require.Equal(t, "text/plain", result.Headers.Get("Content-Type"))
}

// TestGRPCAdapter_HandleRequest_CanonicalizesAHeaderNameOnTheWire pins that a plugin reads one spelling
// of a header name, so the value it echoes is compared against the value under the same key.
func TestGRPCAdapter_HandleRequest_CanonicalizesAHeaderNameOnTheWire(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{echoRequestHeaders: true, rewriteRequestBody: `{"rewritten":true}`}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method:  http.MethodPost,
		Path:    "/original",
		Headers: http.Header{"x-multi": {"a", "b"}},
	})
	require.NoError(t, err)

	require.Equal(t, "a", client.sentRequest.Headers["X-Multi"])
	require.Equal(t, []string{"a", "b"}, client.sentRequest.HeaderValues["X-Multi"].GetValues())
	require.Empty(t, resp.ModifiedRequest.Headers)
}

// TestGRPCAdapter_HandleRequest_ReadsAStatedChange pins that a change a plugin states on the request
// flow reaches mcpd, which is how a plugin built against the current contract asks for an edit.
func TestGRPCAdapter_HandleRequest_ReadsAStatedChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{requestChange: &pluginv1.RequestChange{
		SetHeaders:    map[string]*pluginv1.HeaderValues{"X-Added": {Values: []string{"yes", "also"}}},
		RemoveHeaders: []string{"Authorization"},
		Body:          []byte(`{"stated":true}`),
	}}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodPost,
		Path:   "/original",
	})
	require.NoError(t, err)

	require.NotNil(t, resp.Change)
	require.Equal(t, []string{"yes", "also"}, resp.Change.SetHeaders.Values("X-Added"))
	require.Equal(t, []string{"Authorization"}, resp.Change.RemoveHeaders)

	body, ok := resp.Change.ReplacementBody()
	require.True(t, ok)
	require.Equal(t, []byte(`{"stated":true}`), body)
}

// TestGRPCAdapter_HandleRequest_AnEmptyStatedBodyClearsTheBody pins that a plugin can ask for an empty
// body, which the whole modified request it used to return could not express.
func TestGRPCAdapter_HandleRequest_AnEmptyStatedBodyClearsTheBody(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{requestChange: &pluginv1.RequestChange{Body: []byte{}}}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodPost,
		Path:   "/original",
		Body:   []byte("original"),
	})
	require.NoError(t, err)

	body, ok := resp.Change.ReplacementBody()
	require.True(t, ok, "an empty body is a request to clear the body")
	require.Empty(t, body)
}

// TestGRPCAdapter_HandleRequest_AStatedChangeReplacesTheLegacyField pins the contract's precedence
// rule, so a plugin that sets both for hosts on either side of the change is applied once.
func TestGRPCAdapter_HandleRequest_AStatedChangeReplacesTheLegacyField(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{
		requestChange:      &pluginv1.RequestChange{Body: []byte(`{"stated":true}`)},
		rewriteRequestBody: `{"legacy":true}`,
	}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodPost,
		Path:   "/original",
	})
	require.NoError(t, err)

	require.Nil(t, resp.ModifiedRequest, "a stated change replaces the legacy field in full")

	body, _ := resp.Change.ReplacementBody()
	require.Equal(t, []byte(`{"stated":true}`), body)
}

// TestGRPCAdapter_HandleResponse_DiscardsARequestChange pins the contract's flow rule: a change for
// the request flow means nothing on the response flow.
func TestGRPCAdapter_HandleResponse_DiscardsARequestChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{requestChange: &pluginv1.RequestChange{Body: []byte(`{"stated":true}`)}}
	adapter := newTestAdapter(t, client)

	result, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
	})
	require.NoError(t, err)

	require.Nil(t, result.Change)
}

// TestGRPCAdapter_HandleResponse_ReadsAStatedChange pins that a change a plugin states on the response
// flow reaches mcpd, including the status code, which mcpd reads so it can report declining it.
func TestGRPCAdapter_HandleResponse_ReadsAStatedChange(t *testing.T) {
	t.Parallel()

	status := int32(http.StatusServiceUnavailable)
	client := &stubPluginClient{responseChange: &pluginv1.ResponseChange{
		SetHeaders:    map[string]*pluginv1.HeaderValues{"Set-Cookie": {Values: []string{"a=1", "b=2"}}},
		RemoveHeaders: []string{"X-Internal"},
		StatusCode:    &status,
		Body:          []byte("redacted"),
	}}
	adapter := newTestAdapter(t, client)

	result, err := adapter.HandleResponse(context.Background(), &HTTPResponse{
		Continue:   true,
		StatusCode: http.StatusOK,
	})
	require.NoError(t, err)

	require.NotNil(t, result.Change)
	require.Equal(t, []string{"a=1", "b=2"}, result.Change.SetHeaders.Values("Set-Cookie"))
	require.Equal(t, []string{"X-Internal"}, result.Change.RemoveHeaders)
	require.Equal(t, &status, result.Change.StatusCode)

	body, ok := result.Change.ReplacementBody()
	require.True(t, ok)
	require.Equal(t, []byte("redacted"), body)
}

// TestGRPCAdapter_HandleRequest_DiscardsAResponseChange pins the contract's flow rule in the other
// direction: a change for the response flow means nothing on the request flow.
func TestGRPCAdapter_HandleRequest_DiscardsAResponseChange(t *testing.T) {
	t.Parallel()

	client := &stubPluginClient{responseChange: &pluginv1.ResponseChange{Body: []byte("redacted")}}
	adapter := newTestAdapter(t, client)

	resp, err := adapter.HandleRequest(context.Background(), &HTTPRequest{
		Method: http.MethodGet,
		Path:   "/original",
	})
	require.NoError(t, err)

	require.Nil(t, resp.Change)
}

// TestChangedHeaders_ComparesANameInTheFormTheReplyGaveIt pins which values a returned header is
// compared against. A name the reply gives as a list is compared with every value sent. A name the
// reply gives only as a single value is compared with the one value a reply of that form can read, so
// an echo of it is not read as a change that would drop the rest.
func TestChangedHeaders_ComparesANameInTheFormTheReplyGaveIt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sent     http.Header
		single   map[string]string
		values   map[string]*pluginv1.HeaderValues
		expected http.Header
	}{
		{
			name:   "a list the reply repeats",
			sent:   http.Header{"Accept": {"application/json", "text/event-stream"}},
			single: map[string]string{"Accept": "application/json"},
			values: map[string]*pluginv1.HeaderValues{
				"Accept": {Values: []string{"application/json", "text/event-stream"}},
			},
			expected: nil,
		},
		{
			name:     "a single value the reply echoes",
			sent:     http.Header{"Accept": {"application/json", "text/event-stream"}},
			single:   map[string]string{"Accept": "application/json"},
			values:   nil,
			expected: nil,
		},
		{
			name:   "a multi-value entry holding nothing, which means the reply gave no list",
			sent:   http.Header{"Accept": {"application/json", "text/event-stream"}},
			single: map[string]string{"Accept": "application/json"},
			values: map[string]*pluginv1.HeaderValues{
				"Accept": {Values: nil},
			},
			expected: nil,
		},
		{
			name:   "a list the reply shortens",
			sent:   http.Header{"Accept": {"application/json", "text/event-stream"}},
			single: map[string]string{"Accept": "application/json"},
			values: map[string]*pluginv1.HeaderValues{
				"Accept": {Values: []string{"application/json"}},
			},
			expected: http.Header{"Accept": {"application/json"}},
		},
		{
			name:     "a single value the reply replaces",
			sent:     http.Header{"Accept": {"application/json", "text/event-stream"}},
			single:   map[string]string{"Accept": "text/plain"},
			values:   nil,
			expected: http.Header{"Accept": {"text/plain"}},
		},
		{
			name:     "a name the reply adds",
			sent:     http.Header{"Accept": {"application/json"}},
			single:   map[string]string{"Accept": "application/json", "X-Trace": "1"},
			values:   nil,
			expected: http.Header{"X-Trace": {"1"}},
		},
		{
			name: "one name given as a list beside another given as a single value",
			sent: http.Header{
				"Accept":     {"application/json", "text/event-stream"},
				"Set-Cookie": {"a=1", "b=2"},
			},
			single: map[string]string{"Accept": "application/json", "Set-Cookie": "a=1"},
			values: map[string]*pluginv1.HeaderValues{
				"Accept": {Values: []string{"application/json"}},
			},
			expected: http.Header{"Accept": {"application/json"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reply := &pluginv1.HTTPResponse{Headers: tc.single, HeaderValues: tc.values}

			require.Equal(t, tc.expected, changedHeaders(tc.sent, reply))
		})
	}
}
