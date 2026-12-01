package plugin

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/emptypb"

	pluginv1 "github.com/mozilla-ai/mcpd-plugins-sdk-go/pkg/plugins/v1"

	"github.com/mozilla-ai/mcpd/internal/config"
)

// GRPCAdapter adapts a gRPC plugin client to the Plugin interface.
type GRPCAdapter struct {
	client  pluginv1.PluginClient
	timeout time.Duration
}

// NewGRPCAdapter creates a new gRPC plugin adapter.
func NewGRPCAdapter(client pluginv1.PluginClient, timeout time.Duration) (*GRPCAdapter, error) {
	if client == nil {
		return nil, fmt.Errorf("plugin client cannot be nil")
	}

	return &GRPCAdapter{
		client:  client,
		timeout: timeout,
	}, nil
}

// Capabilities returns the flows this plugin supports.
func (a *GRPCAdapter) Capabilities(ctx context.Context) ([]config.Flow, error) {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	caps, err := a.client.GetCapabilities(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, err
	}

	flows := make([]config.Flow, 0, len(caps.Flows))
	for _, f := range caps.Flows {
		switch f {
		case pluginv1.FlowRequest:
			flows = append(flows, config.FlowRequest)
		case pluginv1.FlowResponse:
			flows = append(flows, config.FlowResponse)
		default:
			return nil, fmt.Errorf("unknown flow: %v", f)
		}
	}

	return flows, nil
}

// CheckHealth verifies the plugin is healthy.
func (a *GRPCAdapter) CheckHealth(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	_, err := a.client.CheckHealth(ctx, &emptypb.Empty{})
	return err
}

// CheckReady verifies the plugin is ready to handle requests.
func (a *GRPCAdapter) CheckReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	_, err := a.client.CheckReady(ctx, &emptypb.Empty{})
	return err
}

// Configure sends configuration to the plugin.
func (a *GRPCAdapter) Configure(ctx context.Context, cfg *pluginv1.PluginConfig) error {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	_, err := a.client.Configure(ctx, cfg)
	return err
}

// HandleRequest processes a request.
func (a *GRPCAdapter) HandleRequest(ctx context.Context, req *HTTPRequest) (*HTTPResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	grpcReq := &pluginv1.HTTPRequest{
		Method:       req.Method,
		Path:         req.Path,
		Headers:      flattenHeaders(req.Headers),
		HeaderValues: headerValues(req.Headers),
		Body:         req.Body,
	}

	grpcResp, err := a.client.HandleRequest(ctx, grpcReq)
	if err != nil {
		return nil, err
	}

	resp := &HTTPResponse{
		Continue:   grpcResp.Continue,
		StatusCode: grpcResp.StatusCode,
		Headers:    expandHeaders(grpcResp.Headers, grpcResp.HeaderValues),
		Body:       grpcResp.Body,
	}

	if c := grpcResp.GetRequestChange(); c != nil {
		resp.Change = requestChange(c)

		return resp, nil
	}

	if mod := modifiedRequest(grpcResp); mod != nil {
		sent := expandHeaders(grpcReq.Headers, grpcReq.HeaderValues)

		resp.ModifiedRequest = &HTTPRequest{
			Method:  mod.Method,
			Path:    mod.Path,
			Headers: changedHeaders(sent, expandHeaders(mod.Headers, mod.HeaderValues)),
			Body:    mod.Body,
		}
	}

	return resp, nil
}

// HandleResponse processes a response.
func (a *GRPCAdapter) HandleResponse(ctx context.Context, resp *HTTPResponse) (*HTTPResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	grpcResp := &pluginv1.HTTPResponse{
		Continue:     resp.Continue,
		StatusCode:   resp.StatusCode,
		Headers:      flattenHeaders(resp.Headers),
		HeaderValues: headerValues(resp.Headers),
		Body:         resp.Body,
	}

	grpcResult, err := a.client.HandleResponse(ctx, grpcResp)
	if err != nil {
		return nil, err
	}

	// A plugin that continues the pipeline is patching the response it was given, so an echoed header
	// is not a change. A plugin that stops the pipeline authored this response itself.
	returned := expandHeaders(grpcResult.Headers, grpcResult.HeaderValues)

	var headers http.Header
	if grpcResult.Continue {
		headers = changedHeaders(expandHeaders(grpcResp.Headers, grpcResp.HeaderValues), returned)
	} else {
		headers = returned
	}

	result := &HTTPResponse{
		Continue:   grpcResult.Continue,
		StatusCode: grpcResult.StatusCode,
		Headers:    headers,
		Body:       grpcResult.Body,
	}

	if c := grpcResult.GetResponseChange(); c != nil {
		result.Change = responseChange(c)

		return result, nil
	}

	if mod := modifiedRequest(grpcResult); mod != nil {
		result.ModifiedRequest = &HTTPRequest{
			Method:  mod.Method,
			Path:    mod.Path,
			Headers: expandHeaders(mod.Headers, mod.HeaderValues),
			Body:    mod.Body,
		}
	}

	return result, nil
}

// Stop performs graceful shutdown.
func (a *GRPCAdapter) Stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	_, err := a.client.Stop(ctx, &emptypb.Empty{})
	return err
}

// flattenHeaders projects h onto the plugin wire format, which carries one value per name.
// Names are canonicalized, so a plugin reads one spelling of a name and changedHeaders compares the
// value it returns against the value under the same key.
// Names are read in sorted order, so two spellings of one name resolve to the same value on every call.
//
// NOTE: This field carries one value per name. A plugin reads a name's remaining values from the
// field headerValues builds.
func flattenHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}

	out := make(map[string]string, len(h))
	for _, name := range slices.Sorted(maps.Keys(h)) {
		if values := h[name]; len(values) > 0 {
			out[http.CanonicalHeaderKey(name)] = values[0]
		}
	}

	return out
}

// headerValues projects h onto the plugin wire format's multi-value field, which carries every value a
// name holds, in the order h holds them.
// Names are canonicalized and read in sorted order, so two spellings of one name resolve to the same
// values on every call.
func headerValues(h http.Header) map[string]*pluginv1.HeaderValues {
	if len(h) == 0 {
		return nil
	}

	out := make(map[string]*pluginv1.HeaderValues, len(h))
	for _, name := range slices.Sorted(maps.Keys(h)) {
		if values := h[name]; len(values) > 0 {
			out[http.CanonicalHeaderKey(name)] = &pluginv1.HeaderValues{Values: slices.Clone(values)}
		}
	}

	return out
}

// expandHeaders returns the plugin wire format as an http.Header holding canonical names.
// A name in values replaces the same name in single, because values carries every value that name
// holds. An entry in values holding no values means the same as no entry.
// Names are read in sorted order, so two spellings of one name resolve to the same value on every call.
func expandHeaders(single map[string]string, values map[string]*pluginv1.HeaderValues) http.Header {
	if len(single) == 0 && len(values) == 0 {
		return nil
	}

	out := make(http.Header, len(single)+len(values))
	for _, name := range slices.Sorted(maps.Keys(single)) {
		out.Set(name, single[name])
	}

	for _, name := range slices.Sorted(maps.Keys(values)) {
		if v := values[name].GetValues(); len(v) > 0 {
			out[http.CanonicalHeaderKey(name)] = slices.Clone(v)
		}
	}

	return out
}

// changedHeaders returns the entries in out whose values differ from the ones sent in, as an
// http.Header holding canonical names. It returns nil when the plugin asked for no header change.
// Both arguments hold the headers as the plugin read them, so the comparison is between value lists.
//
// NOTE: An entry matching what was sent is dropped, because a plugin that echoes the values it was
// given has not asked for a change. This reads a whole request a plugin returned, where a change is
// inferred. A plugin that states its change declares it instead, and nothing here applies to that.
func changedHeaders(sent http.Header, out http.Header) http.Header {
	var changed http.Header

	for _, name := range slices.Sorted(maps.Keys(out)) {
		canonical := http.CanonicalHeaderKey(name)
		if values, ok := sent[canonical]; ok && slices.Equal(values, out[name]) {
			continue
		}

		if changed == nil {
			changed = make(http.Header, len(out))
		}

		changed[canonical] = slices.Clone(out[name])
	}

	return changed
}

// requestChange returns the change a plugin stated for the request flow, as mcpd's own type.
func requestChange(c *pluginv1.RequestChange) *Change {
	return &Change{
		Body:          c.GetBody(),
		RemoveHeaders: c.GetRemoveHeaders(),
		SetHeaders:    expandHeaders(nil, c.GetSetHeaders()),
	}
}

// responseChange returns the change a plugin stated for the response flow, as mcpd's own type.
func responseChange(c *pluginv1.ResponseChange) *Change {
	return &Change{
		Body:          c.GetBody(),
		RemoveHeaders: c.GetRemoveHeaders(),
		SetHeaders:    expandHeaders(nil, c.GetSetHeaders()),
		StatusCode:    c.StatusCode,
	}
}

// modifiedRequest returns the request a plugin asks the host to send in place of the one it received,
// or nil where the plugin asks for no change.
//
// NOTE: The plugin contract deprecates this field in favor of a change that carries only the parts a
// host can apply. The host reads it so a plugin built against the older contract keeps working.
//
//nolint:staticcheck // SA1019: read deliberately, for plugins built against the older contract.
func modifiedRequest(resp *pluginv1.HTTPResponse) *pluginv1.HTTPRequest {
	return resp.ModifiedRequest
}
