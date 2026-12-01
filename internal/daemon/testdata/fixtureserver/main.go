// Command fixtureserver is a test-only MCP server binary used by
// internal/daemon's tests to exercise the daemon's stderr reader against a
// real child process that has completed the MCP initialize handshake.
//
// It is never built by `go build ./...` (the "testdata" directory is
// excluded from wildcard package patterns by the go tool), only by the
// tests themselves via an explicit path.
//
// Its behavior is fixed at build time through the mode variable, which the
// tests set with -ldflags "-X main.mode=<mode>". Baking the mode into the
// binary keeps each test's fixture independent of the binary's file name.
// Recognized modes:
//
//   - modeExitOnTrigger: answers the handshake, then exits once the trigger
//     file exists, which ends the server's stderr stream while the daemon
//     still holds the server registered.
//   - modeStderrOnTrigger: answers the handshake, then writes two lines to
//     stderr once the file named by the FIXTURE_STDERR_TRIGGER environment
//     variable exists. The trigger lets a test choose the moment the write
//     happens, rather than racing the daemon's own startup.
//
// Every fault is fatal and names its cause, so a test bug fails here rather
// than surfacing as an unexplained timeout in the daemon tests.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"
)

const (
	// methodInitialize is the only JSON-RPC method the fixture answers.
	methodInitialize = "initialize"

	// methodNotFoundCode is the JSON-RPC code for an unimplemented method.
	// Declining a method this way drives a client onto the initialize
	// handshake instead of a newer negotiation it might try first.
	methodNotFoundCode = -32601

	modeExitOnTrigger   = "exit-on-trigger"
	modeStderrOnTrigger = "stderr-on-trigger"

	// firstStderrMarker and secondStderrMarker are written back to back when
	// the trigger fires, so both are buffered before a reader wakes. A reader
	// that stops after one line therefore logs only the first. The daemon
	// parses the LEVEL:LOGGER:MESSAGE form, so it logs the final segment
	// alone. The daemon tests carry a copy of both values.
	firstStderrMarker  = "INFO:fixtureserver:stderr-after-startup-first"
	secondStderrMarker = "INFO:fixtureserver:stderr-after-startup-second"

	// triggerEnvVar names the file whose appearance releases the mode's action.
	triggerEnvVar = "FIXTURE_STDERR_TRIGGER"

	triggerPollInterval = 10 * time.Millisecond
)

// mode selects the fixture's behavior. It is set at build time via
// -ldflags "-X main.mode=<mode>"; an empty or unknown value is a test bug
// and fails fast rather than silently answering the handshake anyway.
var mode string

// implementation identifies the server in an initialize result.
type implementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// initializeResult is the subset of the MCP initialize result a client needs
// to reach the initialized state.
type initializeResult struct {
	Capabilities    map[string]any `json:"capabilities"`
	ProtocolVersion string         `json:"protocolVersion"`
	ServerInfo      implementation `json:"serverInfo"`
}

// request is the subset of a JSON-RPC request the fixture reads.
type request struct {
	ID     *json.RawMessage `json:"id"`
	Method string           `json:"method"`
	Params struct {
		ProtocolVersion string `json:"protocolVersion"`
	} `json:"params"`
}

// response is a JSON-RPC response carrying either a result or an error.
type response struct {
	Error   *responseError   `json:"error,omitempty"`
	ID      *json.RawMessage `json:"id"`
	JSONRPC string           `json:"jsonrpc"`
	Result  any              `json:"result,omitempty"`
}

// responseError is the error member of a JSON-RPC response.
type responseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func main() {
	switch mode {
	case modeExitOnTrigger, modeStderrOnTrigger:
	default:
		log.Fatalf("fixtureserver: unknown mode '%s' (build with -ldflags \"-X main.mode=<mode>\")", mode)
	}

	go actOnTrigger(os.Getenv(triggerEnvVar))

	serve()
}

// serve answers JSON-RPC requests read from stdin until the stream ends. It
// echoes the client's protocol version so the handshake agrees on a revision
// the client already supports.
func serve() {
	decoder := json.NewDecoder(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)

	for {
		var req request

		switch err := decoder.Decode(&req); {
		case err == nil:
		case errors.Is(err, io.EOF):
			// The daemon closed stdin, which is the ordinary way to stop.
			return
		default:
			log.Fatalf("fixtureserver: reading a request: %v", err)
		}

		// A notification carries no ID and takes no response.
		if req.ID == nil {
			continue
		}

		res := response{JSONRPC: "2.0", ID: req.ID}
		if req.Method == methodInitialize {
			res.Result = initializeResult{
				Capabilities:    map[string]any{},
				ProtocolVersion: req.Params.ProtocolVersion,
				ServerInfo:      implementation{Name: "fixtureserver", Version: "0.0.1"},
			}
		} else {
			res.Error = &responseError{Code: methodNotFoundCode, Message: "method not found"}
		}

		// A write failure here means the daemon closed stdout, which is the
		// ordinary way to stop.
		if err := encoder.Encode(res); err != nil {
			return
		}
	}
}

// actOnTrigger performs the mode's action once path exists: modeStderrOnTrigger
// writes the marker to stderr, and modeExitOnTrigger exits. An empty path
// disables both.
func actOnTrigger(path string) {
	if path == "" {
		return
	}

	for {
		switch _, err := os.Stat(path); {
		case err == nil:
			if mode == modeExitOnTrigger {
				os.Exit(0)
			}

			for _, marker := range []string{firstStderrMarker, secondStderrMarker} {
				if _, err := fmt.Fprintln(os.Stderr, marker); err != nil {
					log.Fatalf("fixtureserver: writing to stderr: %v", err)
				}
			}

			return
		case errors.Is(err, os.ErrNotExist):
			time.Sleep(triggerPollInterval)
		default:
			log.Fatalf("fixtureserver: watching the trigger file: %v", err)
		}
	}
}
