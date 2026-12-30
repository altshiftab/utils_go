package rest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	altshiftContext "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor"
	"github.com/altshiftab/utils_go/pkg/log/http_logger"
	"github.com/altshiftab/utils_go/pkg/log/http_logger/http_logger_config"
)

type testValue struct {
	Name string `json:"name"`
}

type testPage struct {
	Items         []string `json:"items"`
	NextPageToken string   `json:"nextPageToken"`
}

func testServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

// own is the options of a request to the server by its own client: a response without a body goes back to
// http.DefaultTransport's pool before its caller has it, and another test's server Close, closing that pool's idle
// connections, can break it there.
func own(server *httptest.Server) []fetch_config.Option {
	return []fetch_config.Option{fetch_config.WithHttpClient(server.Client())}
}

func TestGetJson(t *testing.T) {
	t.Parallel()

	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, &testValue{Name: "value"}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	value, err := GetJson[testValue](context.Background(), server.URL, own(server))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if value.Name != "value" {
		t.Errorf("expected name 'value', got %q", value.Name)
	}
}

func TestGetBytes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name            string
		status          int
		wantErr         bool
		wantBody        string
		wantContentType string
	}{
		{name: "ok", status: http.StatusOK, wantBody: "%PDF-1.7", wantContentType: "application/pdf"},
		{name: "not found", status: http.StatusNotFound, wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/pdf")
				w.WriteHeader(testCase.status)
				if _, err := w.Write([]byte("%PDF-1.7")); err != nil {
					t.Errorf("write: %v", err)
				}
			})

			body, contentType, err := GetBytes(context.Background(), server.URL, own(server))
			if (err != nil) != testCase.wantErr {
				t.Fatalf("%s: err = %v, want error %t", testCase.name, err, testCase.wantErr)
			}
			if string(body) != testCase.wantBody {
				t.Errorf("%s: body = %q, want %q", testCase.name, body, testCase.wantBody)
			}
			if contentType != testCase.wantContentType {
				t.Errorf("%s: content type = %q, want %q", testCase.name, contentType, testCase.wantContentType)
			}
		})
	}
}

func TestGetJson_CancelledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := GetJson[testValue](ctx, "http://localhost", nil); err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
}

func TestSendJson(t *testing.T) {
	t.Parallel()

	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}

		var input testValue
		if err := json.UnmarshalRead(r.Body, &input); err != nil {
			t.Errorf("decode: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, &testValue{Name: input.Name + "-updated"}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	value, err := SendJson[testValue](
		context.Background(),
		http.MethodPut,
		server.URL,
		&testValue{Name: "value"},
		own(server),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if value.Name != "value-updated" {
		t.Errorf("expected name 'value-updated', got %q", value.Name)
	}
}

func TestSendBytes(t *testing.T) {
	t.Parallel()

	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}
		if contentType := r.Header.Get("Content-Type"); contentType != "text/csv" {
			t.Errorf("Content-Type = %q, want text/csv", contentType)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, &testValue{Name: string(body)}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	value, err := SendBytes[testValue](context.Background(), http.MethodPut, server.URL, []byte("a,b\n1,2\n"), "text/csv", own(server))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if value.Name != "a,b\n1,2\n" {
		t.Errorf("echoed body = %q", value.Name)
	}
}

func TestDo(t *testing.T) {
	t.Parallel()

	var seenMethod string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		w.WriteHeader(http.StatusNoContent)
	})

	if err := Do(context.Background(), http.MethodDelete, server.URL, own(server)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seenMethod != http.MethodDelete {
		t.Errorf("expected DELETE, got %s", seenMethod)
	}
}

func TestDoWithBody(t *testing.T) {
	t.Parallel()

	var seenBody testValue
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if err := json.UnmarshalRead(r.Body, &seenBody); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte("{}")); err != nil {
			t.Errorf("write: %v", err)
		}
	})

	err := DoWithBody(context.Background(), http.MethodPost, server.URL, &testValue{Name: "value"}, own(server))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seenBody.Name != "value" {
		t.Errorf("expected body name 'value', got %q", seenBody.Name)
	}
}

func TestListPaginated(t *testing.T) {
	t.Parallel()

	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		page := &testPage{Items: []string{"a", "b"}, NextPageToken: "next"}
		if r.URL.Query().Get("pageToken") == "next" {
			page = &testPage{Items: []string{"c"}}
		}

		if err := json.MarshalWrite(w, page); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	items, err := ListPaginated(
		context.Background(),
		func(pageToken string) string {
			if pageToken == "" {
				return server.URL
			}
			return server.URL + "?pageToken=" + pageToken
		},
		func(response *testPage) ([]string, string) { return response.Items, response.NextPageToken },
		own(server),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := []string{"a", "b", "c"}
	if len(items) != len(expected) {
		t.Fatalf("expected %d items, got %d", len(expected), len(items))
	}
	for i, item := range items {
		if item != expected[i] {
			t.Errorf("expected item %d to be %q, got %q", i, expected[i], item)
		}
	}
}

// privateSentinel stands for what was searched for and what a refusal's body says of it.
const privateSentinel = "SENTINEL-SEARCH-41d9"

// loggedError is the error as a logger that masks nothing writes it.
func loggedError(t *testing.T, err error) string {
	t.Helper()

	var buffer bytes.Buffer
	logger := http_logger.New(
		http_logger_config.WithWriter(&buffer),
		http_logger_config.WithHttpContextExtractor(http_context_extractor.New()),
	)
	logger.ErrorContext(altshiftContext.WithError(context.Background(), err), "The request failed.")
	return buffer.String()
}

// refusalBody is the body of the refusal an error carries in its HTTP context, as a client reads it to tell one
// refusal from another.
func refusalBody(err error) string {
	contextError, ok := errors.AsType[altshiftErrors.ContextErrorI](err)
	if !ok || contextError == nil {
		return ""
	}
	errorContext := contextError.GetContext()
	if errorContext == nil || *errorContext == nil {
		return ""
	}
	httpContext, ok := (*errorContext).Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext)
	if !ok || httpContext == nil {
		return ""
	}
	return string(httpContext.ResponseBody)
}

// Every helper's error leaves out the query and the bodies: what these APIs carry is private. A refusal's body stays
// readable from the error, which is how a client tells one refusal from another, but is not logged.
func TestHelpers_Private(t *testing.T) {
	t.Parallel()

	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"` + privateSentinel + `"}}`))
	})
	urlString := server.URL + "/search?q=" + privateSentinel
	body := &testValue{Name: privateSentinel}

	testCases := []struct {
		name string
		call func(ctx context.Context) error
	}{
		{name: "GetJson", call: func(ctx context.Context) error {
			_, err := GetJson[testValue](ctx, urlString, own(server))
			return err
		}},
		{name: "GetBytes", call: func(ctx context.Context) error {
			_, _, err := GetBytes(ctx, urlString, own(server))
			return err
		}},
		{name: "SendJson", call: func(ctx context.Context) error {
			_, err := SendJson[testValue](ctx, http.MethodPost, urlString, body, own(server))
			return err
		}},
		{name: "SendBytes", call: func(ctx context.Context) error {
			_, err := SendBytes[testValue](ctx, http.MethodPost, urlString, []byte(privateSentinel), "text/plain", own(server))
			return err
		}},
		{name: "Do", call: func(ctx context.Context) error {
			return Do(ctx, http.MethodDelete, urlString, own(server))
		}},
		{name: "SendJsonForLocation", call: func(ctx context.Context) error {
			_, err := SendJsonForLocation(ctx, http.MethodPost, urlString, body, own(server))
			return err
		}},
		{name: "DoWithBody", call: func(ctx context.Context) error {
			return DoWithBody(ctx, http.MethodPost, urlString, body, own(server))
		}},
		{name: "ListPaginated", call: func(ctx context.Context) error {
			_, err := ListPaginated(
				ctx,
				func(string) string { return urlString },
				func(page *testPage) ([]string, string) { return page.Items, page.NextPageToken },
				own(server),
			)
			return err
		}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := testCase.call(context.Background())
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), privateSentinel) {
				t.Errorf("the error's message carries the sentinel: %s", err.Error())
			}
			if line := loggedError(t, err); strings.Contains(line, privateSentinel) {
				t.Errorf("the logged error carries the sentinel: %s", line)
			}
			if body := refusalBody(err); !strings.Contains(body, privateSentinel) {
				t.Errorf("the refusal's body cannot be read from the error: %q", body)
			}
		})
	}
}

func TestWithoutQuery(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "a query", raw: "https://gmail.googleapis.com/gmail/v1/users/me/threads?q=x&pageToken=y", want: "https://gmail.googleapis.com/gmail/v1/users/me/threads"},
		{name: "a fragment and user information", raw: "https://user@example.com/a#frag", want: "https://example.com/a"},
		{name: "an escaped path is kept as it is", raw: "https://example.com/a%2Fb?q=x", want: "https://example.com/a%2Fb"},
		{name: "no query", raw: "https://example.com/a", want: "https://example.com/a"},
		{name: "unparseable", raw: "https://[::1", want: ""},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := withoutQuery(testCase.raw); got != testCase.want {
				t.Errorf("withoutQuery(%q) = %q, want %q", testCase.raw, got, testCase.want)
			}
		})
	}
}

// TestSendJsonForLocation checks that the address an answer names is given, and that one that cannot be read is an
// error that does not repeat it.
func TestSendJsonForLocation(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		location string
		want     string
		wantErr  error
	}{
		{name: "an address", location: "https://uploads.example.test/x?upload_id=1", want: "https://uploads.example.test/x?upload_id=1"},
		{name: "none", wantErr: ErrNoLocation},
		{name: "not an address", location: "https://uploads.example.test/%zz?upload_id=" + privateSentinel, wantErr: ErrNoLocation},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("method = %s, want POST", r.Method)
				}
				if testCase.location != "" {
					w.Header().Set("Location", testCase.location)
				}
			})
			got, err := SendJsonForLocation(context.Background(), http.MethodPost, server.URL, &testValue{Name: "a"}, own(server))
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("err = %v, want %v", err, testCase.wantErr)
			}
			if err != nil {
				if strings.Contains(loggedError(t, err), privateSentinel) {
					t.Errorf("the error repeats the address: %v", err)
				}
				return
			}
			if got.String() != testCase.want {
				t.Errorf("location = %s, want %s", got, testCase.want)
			}
		})
	}
}
