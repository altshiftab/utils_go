package mcp

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	altshiftHttpLogger "github.com/altshiftab/utils_go/pkg/log/http_logger"
	"github.com/altshiftab/utils_go/pkg/log/http_logger/http_logger_config"
)

// ecsObjects are the top-level names Elasticsearch maps as objects, which a line refused whole if
// any of them holds a string or a number.
var ecsObjects = []string{
	"error", "url", "user", "file", "source", "destination", "client", "server", "host", "group", "tls",
	"process", "service", "event", "http", "dns", "network", "observer", "organization", "threat", "log",
	"cloud", "container", "agent", "related", "rule", "package", "email", "geo", "os", "user_agent",
	"trace", "transaction", "span", "labels",
}

// TestServer_Handle_LogsErrorObject holds what the server logs of a failure to the shape the log
// store maps, written by the logger a Cloud Run service builds: error an object with its message,
// never the error's text.
//
//nolint:paralleltest // Swaps the default logger, which is global and which the server logs through, to read what is logged.
func TestServer_Handle_LogsErrorObject(t *testing.T) {
	unmarshallable := map[string]any{"channel": make(chan int)}

	testCases := []struct {
		name string
		tool *Tool
		body string
		// message is the line's message.
		message string
		// wantTool is the tool the line names, if it names one.
		wantTool string
		// errorMessage is what the error's message says, in part.
		errorMessage string
	}{
		{
			name: "a tool failing",
			tool: &Tool{
				Name:        "broken",
				InputSchema: map[string]any{"type": "object"},
				Call: func(context.Context, jsontext.Value) (any, error) {
					return nil, errBroke
				},
			},
			body:         `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"broken"}}`,
			message:      "An MCP tool failed.",
			wantTool:     "broken",
			errorMessage: "tool call: the tool broke",
		},
		{
			name: "a result that cannot be marshalled",
			tool: &Tool{
				Name:        "unmarshallable",
				InputSchema: map[string]any{"type": "object"},
				Call: func(context.Context, jsontext.Value) (any, error) {
					return unmarshallable, nil
				},
			},
			body:         `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"unmarshallable"}}`,
			message:      "An MCP tool's result could not be marshalled.",
			wantTool:     "unmarshallable",
			errorMessage: "json marshal",
		},
		{
			name:         "a response that cannot be marshalled",
			tool:         &Tool{Name: "unlisted", InputSchema: unmarshallable},
			body:         `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
			message:      "An MCP response could not be marshalled.",
			errorMessage: "json marshal",
		},
	}

	//nolint:paralleltest // Same reason: each case swaps the default logger for one it can read.
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var buffer bytes.Buffer
			previous := slog.Default()
			t.Cleanup(func() { slog.SetDefault(previous) })
			slog.SetDefault(
				altshiftHttpLogger.New(
					http_logger_config.WithWriter(&buffer),
					http_logger_config.WithGcp(true),
					http_logger_config.WithLogLevel(slog.LevelInfo),
				).Logger,
			)

			server := &Server{Info: &Implementation{Name: "example", Version: "1.0.0"}, Tools: []*Tool{testCase.tool}}
			server.Handle(t.Context(), http.Header{}, []byte(testCase.body))

			var found map[string]any
			for line := range strings.Lines(buffer.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("%s: the line is not JSON: %v: %s", testCase.name, err, line)
				}
				for _, name := range ecsObjects {
					if value, ok := entry[name]; ok {
						if _, isObject := value.(map[string]any); !isObject {
							t.Errorf("%s: %s is not an object: %s", testCase.name, name, line)
						}
					}
				}
				if entry["message"] == testCase.message {
					found = entry
				}
			}
			if found == nil {
				t.Fatalf("%s: no line %q: %s", testCase.name, testCase.message, buffer.String())
			}

			errorObject, _ := found["error"].(map[string]any)
			errorMessage, _ := errorObject["message"].(string)
			if !strings.Contains(errorMessage, testCase.errorMessage) {
				t.Errorf("%s: error.message %q, want it to say %q: %v", testCase.name, errorMessage, testCase.errorMessage, found)
			}

			tool, named := found["tool"]
			if testCase.wantTool == "" && named {
				t.Errorf("%s: names a tool: %v", testCase.name, found)
			}
			if testCase.wantTool != "" && tool != testCase.wantTool {
				t.Errorf("%s: tool %v, want %q", testCase.name, tool, testCase.wantTool)
			}
		})
	}
}
