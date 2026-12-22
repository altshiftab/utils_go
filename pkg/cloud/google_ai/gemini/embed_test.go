package gemini

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"testing"

	"github.com/altshiftab/utils_go/pkg/cloud/google_ai/gemini/types/batch_embed_contents_request"
	"github.com/altshiftab/utils_go/pkg/cloud/google_ai/gemini/types/embed_content_request"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftHttpErrors "github.com/altshiftab/utils_go/pkg/http/errors"
)

func TestBatchEmbedContents(t *testing.T) {
	t.Parallel()

	var received batch_embed_contents_request.BatchEmbedContentsRequest

	client := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/v1beta/models/gemini-embedding-2:batchEmbedContents" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if apiKey := r.Header.Get("x-goog-api-key"); apiKey != "test-key" {
			t.Errorf("expected api key 'test-key', got %q", apiKey)
		}
		if err := json.UnmarshalRead(r.Body, &received); err != nil {
			t.Errorf("unmarshal: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"embeddings":[{"values":[0.5,-0.25]},{"values":[1,0]}],"usageMetadata":{"promptTokenCount":7}}`))
	})

	first := embed_content_request.NewText("first")
	first.OutputDimensionality = 2
	second := embed_content_request.NewText("second")
	second.Model = "models/named-by-caller"

	response, err := client.BatchEmbedContents(
		context.Background(),
		"gemini-embedding-2",
		&batch_embed_contents_request.BatchEmbedContentsRequest{
			Requests: []*embed_content_request.EmbedContentRequest{first, second},
		},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(received.Requests) != 2 {
		t.Fatalf("expected 2 requests sent, got %d", len(received.Requests))
	}
	if model := received.Requests[0].Model; model != "models/gemini-embedding-2" {
		t.Errorf("expected the call's model filled in, got %q", model)
	}
	if model := received.Requests[1].Model; model != "models/named-by-caller" {
		t.Errorf("expected the caller's model kept, got %q", model)
	}
	if received.Requests[0].Content == nil || len(received.Requests[0].Content.Parts) != 1 ||
		received.Requests[0].Content.Parts[0].Text != "first" {
		t.Errorf("unexpected first content: %+v", received.Requests[0].Content)
	}
	if dimensions := received.Requests[0].OutputDimensionality; dimensions != 2 {
		t.Errorf("expected output dimensionality 2, got %d", dimensions)
	}
	if first.Model != "" {
		t.Errorf("expected the caller's request left as given, got model %q", first.Model)
	}

	if len(response.Embeddings) != 2 {
		t.Fatalf("expected 2 embeddings, got %d", len(response.Embeddings))
	}
	if values := response.Embeddings[0].Values; len(values) != 2 || values[0] != 0.5 || values[1] != -0.25 {
		t.Errorf("unexpected first embedding: %v", values)
	}
	if response.UsageMetadata == nil || response.UsageMetadata.PromptTokenCount != 7 {
		t.Errorf("unexpected usage metadata: %+v", response.UsageMetadata)
	}
}

func TestBatchEmbedContents_Refusals(t *testing.T) {
	t.Parallel()

	one := []*embed_content_request.EmbedContentRequest{embed_content_request.NewText("text")}

	testCases := []struct {
		name       string
		model      string
		request    *batch_embed_contents_request.BatchEmbedContentsRequest
		status     int
		body       string
		expectCall bool
		check      func(t *testing.T, err error)
	}{
		{
			name:    "empty model",
			request: &batch_embed_contents_request.BatchEmbedContentsRequest{Requests: one},
			check: func(t *testing.T, err error) {
				t.Helper()
				if _, ok := errors.AsType[*empty_error.Error](err); !ok {
					t.Errorf("expected an empty error, got %v", err)
				}
			},
		},
		{
			name:  "nil request",
			model: "gemini-embedding-2",
			check: func(t *testing.T, err error) {
				t.Helper()
				if _, ok := errors.AsType[*nil_error.Error](err); !ok {
					t.Errorf("expected a nil error, got %v", err)
				}
			},
		},
		{
			name:    "no requests",
			model:   "gemini-embedding-2",
			request: &batch_embed_contents_request.BatchEmbedContentsRequest{},
			check: func(t *testing.T, err error) {
				t.Helper()
				if _, ok := errors.AsType[*empty_error.Error](err); !ok {
					t.Errorf("expected an empty error, got %v", err)
				}
			},
		},
		{
			name:  "nil entry",
			model: "gemini-embedding-2",
			request: &batch_embed_contents_request.BatchEmbedContentsRequest{
				Requests: []*embed_content_request.EmbedContentRequest{nil},
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				if _, ok := errors.AsType[*nil_error.Error](err); !ok {
					t.Errorf("expected a nil error, got %v", err)
				}
			},
		},
		{
			name:       "fewer embeddings than requests",
			model:      "gemini-embedding-2",
			request:    &batch_embed_contents_request.BatchEmbedContentsRequest{Requests: one},
			status:     http.StatusOK,
			body:       `{"embeddings":[]}`,
			expectCall: true,
			check: func(t *testing.T, err error) {
				t.Helper()
				if !errors.Is(err, ErrEmbeddingCountMismatch) {
					t.Errorf("expected a count mismatch, got %v", err)
				}
			},
		},
		{
			name:       "quota refused",
			model:      "gemini-embedding-2",
			request:    &batch_embed_contents_request.BatchEmbedContentsRequest{Requests: one},
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"code":429}}`,
			expectCall: true,
			check: func(t *testing.T, err error) {
				t.Helper()
				statusCodeError, ok := errors.AsType[*altshiftHttpErrors.Non2xxStatusCodeError](err)
				if !ok || statusCodeError.StatusCode != http.StatusTooManyRequests {
					t.Errorf("expected a 429 status code error, got %v", err)
				}
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			called := false
			client := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(testCase.status)
				_, _ = w.Write([]byte(testCase.body))
			})

			_, err := client.BatchEmbedContents(context.Background(), testCase.model, testCase.request)
			if err == nil {
				t.Fatal("expected an error")
			}
			testCase.check(t, err)
			if called != testCase.expectCall {
				t.Errorf("expected the server called: %v, got %v", testCase.expectCall, called)
			}
		})
	}
}
