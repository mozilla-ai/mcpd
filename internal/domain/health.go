package domain

import "time"

const (
	HealthStatusOK          HealthStatus = "ok"
	HealthStatusTimeout     HealthStatus = "timeout"
	HealthStatusUnreachable HealthStatus = "unreachable"
	HealthStatusUnknown     HealthStatus = "unknown"
)

// HealthStatus represents the internal state of an MCP server's availability.
type HealthStatus string

// ServerHealth tracks the internal health state for an MCP server.
type ServerHealth struct {
	Name           ServerName
	Status         HealthStatus
	Latency        *time.Duration
	LastChecked    *time.Time
	LastSuccessful *time.Time
}

// Clone returns an independent copy of the health record, preserving nil fields.
func (h ServerHealth) Clone() ServerHealth {
	if h.Latency != nil {
		h.Latency = new(*h.Latency)
	}
	if h.LastChecked != nil {
		h.LastChecked = new(*h.LastChecked)
	}
	if h.LastSuccessful != nil {
		h.LastSuccessful = new(*h.LastSuccessful)
	}
	return h
}
