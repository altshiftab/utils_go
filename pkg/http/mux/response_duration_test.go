package mux

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
)

// TestResponseServedRecordSaysHowLongTheRequestTook verifies that the record of a response served,
// written through the logger a service logs its requests with, says how long the request took: an
// event.duration in nanoseconds beside the event's action, and the response it is the record of.
//
//nolint:paralleltest // The cases swap the default logger, which is global, to read what is logged.
func TestResponseServedRecordSaysHowLongTheRequestTook(t *testing.T) {
	const servedHost = "open.home.arpa"

	testCases := []struct {
		name string
		// took is how long the endpoint takes to answer.
		took time.Duration
	}{
		{name: "an endpoint that takes a while", took: 300 * time.Millisecond},
		{name: "an endpoint that answers at once"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mux := New(&endpointPkg.Endpoint{
					Path:   "/x",
					Method: http.MethodGet,
					Public: true,
					Handler: func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
						// The bubble's clock moves only when everything in it waits, so the
						// request takes exactly this long.
						time.Sleep(testCase.took)
						return &muxResponse.Response{Body: []byte("ok")}, nil
					},
				})
				// The mux is served through a vhost mux, as a service's is, which is what logs
				// the response; the mux in front of it is not to log it a second time.
				mux.DoneCallback = nil

				vhostMux := &VhostMux{
					HostToSpecification: map[string]*VhostMuxSpecification{servedHost: {Mux: mux}},
				}
				vhostMux.DoneCallback = ResponseServedCallback(slog.LevelInfo)

				request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+servedHost+"/x", nil)
				request.Host = servedHost
				request.RemoteAddr = "192.0.2.10:54321"

				logged, status := captureVhostLog(t, vhostMux, request)
				if status != http.StatusOK {
					t.Fatalf("status = %d, want %d", status, http.StatusOK)
				}

				var record struct {
					Event struct {
						Action   string `json:"action"`
						Duration *int64 `json:"duration"`
					} `json:"event"`
					Http struct {
						Response struct {
							StatusCode int `json:"status_code"`
						} `json:"response"`
					} `json:"http"`
				}
				if err := json.Unmarshal([]byte(logged), &record); err != nil {
					t.Fatalf("json unmarshal: %v\n%s", err, logged)
				}

				if record.Event.Action != "http_response_served" {
					t.Errorf("event.action = %q\n%s", record.Event.Action, logged)
				}
				if record.Http.Response.StatusCode != http.StatusOK {
					t.Errorf("http.response.status_code = %d\n%s", record.Http.Response.StatusCode, logged)
				}
				if record.Event.Duration == nil {
					t.Fatalf("no event.duration\n%s", logged)
				}
				if got, want := *record.Event.Duration, testCase.took.Nanoseconds(); got != want {
					t.Errorf("event.duration = %d, want %d", got, want)
				}
			})
		})
	}
}
