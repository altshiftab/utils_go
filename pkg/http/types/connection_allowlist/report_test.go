package connection_allowlist_test

import (
	jsonv2 "encoding/json/v2"
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	"github.com/altshiftab/utils_go/pkg/http/types/reporting_api"
	altshiftJsonSchema "github.com/altshiftab/utils_go/pkg/json/schema"
)

func TestConnectionAllowlistViolationReportBodyMessage(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		body     *connection_allowlist.ConnectionAllowlistViolationReportBody
		expected string
	}{
		{
			name: "a blocked connection",
			body: &connection_allowlist.ConnectionAllowlistViolationReportBody{
				Connection:  "https://other.example/collect",
				Disposition: connection_allowlist.DispositionEnforce,
			},
			expected: "A connection to https://other.example/collect was blocked by the page's connection allowlist.",
		},
		{
			name: "a connection that was only reported",
			body: &connection_allowlist.ConnectionAllowlistViolationReportBody{
				Connection:  "https://other.example/collect",
				Disposition: connection_allowlist.DispositionReport,
			},
			expected: "A connection to https://other.example/collect would have been blocked by the page's connection allowlist.",
		},
		{
			name: "webrtc",
			body: &connection_allowlist.ConnectionAllowlistViolationReportBody{
				Connection:  "webrtc",
				Disposition: connection_allowlist.DispositionEnforce,
			},
			expected: "A WebRTC connection was blocked by the page's connection allowlist.",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := testCase.body.Message(); got != testCase.expected {
				t.Errorf("Message() = %q, want %q", got, testCase.expected)
			}
		})
	}
}

// The body is written by the browser, so the schema has to take what Chromium sends: the two
// members Chromium 158 was seen to send, and the four its later source writes, an empty allowlist
// among them.
func TestConnectionAllowlistViolationReportSchema(t *testing.T) {
	t.Parallel()

	schema, err := altshiftJsonSchema.NewFromType[[]*reporting_api.Report[*connection_allowlist.ConnectionAllowlistViolationReportBody]]()
	if err != nil {
		t.Fatalf("new from type: %v", err)
	}
	if err := schema.Resolve(nil); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	testCases := []struct {
		name        string
		payload     string
		expectValid bool
		// bare is a body that names neither the document nor the allowlist.
		bare bool
	}{
		{
			// As Chromium 158 posted it for a frame the page's allowlist did not name, the hosts aside.
			name:        "what chromium 158 sends",
			payload:     `[{"age":1,"body":{"connection":"https://other.example/frame?f=1","disposition":"report"},"type":"connection-allowlist","url":"https://www.example/","user_agent":"ua"}]`,
			expectValid: true,
			bare:        true,
		},
		{
			name:        "a blocked connection",
			payload:     `[{"age":3,"type":"connection-allowlist","url":"https://www.example/","user_agent":"ua","body":{"url":"https://www.example/","connection":"https://other.example/collect","allowlist":["https://www.example","https://cdn.example"],"disposition":"enforce"}}]`,
			expectValid: true,
		},
		{
			name:        "webrtc against an allowlist that names nothing",
			payload:     `[{"age":0,"type":"connection-allowlist","url":"https://www.example/","user_agent":"ua","body":{"url":"https://www.example/","connection":"webrtc","allowlist":[],"disposition":"report"}}]`,
			expectValid: true,
		},
		{
			name:        "a member a later draft adds to the body",
			payload:     `[{"age":0,"type":"connection-allowlist","url":"https://www.example/","user_agent":"ua","body":{"url":"https://www.example/","connection":"webrtc","allowlist":[],"disposition":"report","sourceFile":"https://www.example/app.js"}}]`,
			expectValid: true,
		},
		{
			name:        "a body that names no connection",
			payload:     `[{"age":0,"type":"connection-allowlist","url":"https://www.example/","user_agent":"ua","body":{"url":"https://www.example/","allowlist":[],"disposition":"report"}}]`,
			expectValid: false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var instance any
			if err := jsonv2.Unmarshal([]byte(testCase.payload), &instance); err != nil {
				t.Fatalf("json unmarshal: %v", err)
			}

			err := schema.Validate(instance)
			if testCase.expectValid && err != nil {
				t.Errorf("expected the batch to validate, got %v", err)
			}
			if !testCase.expectValid && err == nil {
				t.Error("expected the batch to be refused")
			}

			if !testCase.expectValid {
				return
			}

			var reports []*reporting_api.Report[*connection_allowlist.ConnectionAllowlistViolationReportBody]
			if err := jsonv2.Unmarshal([]byte(testCase.payload), &reports); err != nil {
				t.Fatalf("json unmarshal: %v", err)
			}
			if len(reports) != 1 || reports[0] == nil || reports[0].Body == nil {
				t.Fatalf("reports = %+v, want one with a body", reports)
			}
			body := reports[0].Body
			if body.Connection == "" || body.Disposition == "" {
				t.Errorf("body = %+v, want its members read", body)
			}
			if expectedUrl := map[bool]string{false: "https://www.example/", true: ""}[testCase.bare]; body.Url != expectedUrl {
				t.Errorf("body names the document %q, want %q", body.Url, expectedUrl)
			}
			// The document is named by the report whatever its body says.
			if reports[0].URL != "https://www.example/" {
				t.Errorf("the report names the document %q", reports[0].URL)
			}
		})
	}
}
