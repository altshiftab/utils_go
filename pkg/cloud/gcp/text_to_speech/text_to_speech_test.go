package text_to_speech

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/text_to_speech/text_to_speech_config"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
)

func textRequest(text string) *SynthesizeSpeechRequest {
	return &SynthesizeSpeechRequest{
		Input:       &SynthesisInput{Text: text},
		Voice:       &VoiceSelectionParams{LanguageCode: "en-US", Name: "en-US-Chirp3-HD-Orus"},
		AudioConfig: &AudioConfig{AudioEncoding: AudioEncodingMp3},
	}
}

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}

	return NewClient(
		text_to_speech_config.WithBaseUrl(u),
		text_to_speech_config.WithFetchOptions(fetch_config.WithHttpClient(server.Client())),
	)
}

func TestSynthesizeSpeech(t *testing.T) {
	t.Parallel()

	audio := []byte("ID3\x04\x00 not really mp3")

	testCases := []struct {
		name     string
		status   int
		response string
		expected []byte
		wantErr  bool
		// wantMessage is what the error must say.
		wantMessage string
	}{
		{
			name:     "audio",
			status:   http.StatusOK,
			response: `{"audioContent":"` + base64.StdEncoding.EncodeToString(audio) + `"}`,
			expected: audio,
		},
		{name: "no audio", status: http.StatusOK, response: `{}`, wantErr: true},
		{name: "audio that is not base64", status: http.StatusOK, response: `{"audioContent":"!!"}`, wantErr: true},
		{name: "a body that is not json", status: http.StatusOK, response: `nope`, wantErr: true},
		{
			name:     "a refusal",
			status:   http.StatusBadRequest,
			response: `{"error":{"code":400,"message":"This request contains sentences that are too long.","status":"INVALID_ARGUMENT"}}`,
			wantErr:  true,
			// Google's reason, which the status alone does not give.
			wantMessage: "This request contains sentences that are too long.",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var gotMethod, gotPath string
			var gotBody map[string]any
			client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				if err := json.Unmarshal(body, &gotBody); err != nil {
					t.Errorf("unmarshal body: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(testCase.status)
				_, _ = w.Write([]byte(testCase.response))
			})

			got, err := client.SynthesizeSpeech(context.Background(), textRequest("Hello."))
			if (err != nil) != testCase.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, testCase.wantErr)
			}
			if testCase.wantMessage != "" && !strings.Contains(err.Error(), testCase.wantMessage) {
				t.Errorf("err = %q, want it to say %q", err, testCase.wantMessage)
			}
			if string(got) != string(testCase.expected) {
				t.Errorf("audio = %q, want %q", got, testCase.expected)
			}

			if gotMethod != http.MethodPost || gotPath != "/v1/text:synthesize" {
				t.Errorf("request = %s %s, want POST /v1/text:synthesize", gotMethod, gotPath)
			}
			expectedBody := map[string]any{
				"input":       map[string]any{"text": "Hello."},
				"voice":       map[string]any{"languageCode": "en-US", "name": "en-US-Chirp3-HD-Orus"},
				"audioConfig": map[string]any{"audioEncoding": "MP3"},
			}
			if !reflect.DeepEqual(gotBody, expectedBody) {
				t.Errorf("body = %v, want %v", gotBody, expectedBody)
			}
		})
	}
}

func TestSynthesizeSpeech_InvalidRequest(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		modify  func(request *SynthesizeSpeechRequest) *SynthesizeSpeechRequest
		wantNil bool
		wantErr error
	}{
		{name: "no request", modify: func(*SynthesizeSpeechRequest) *SynthesizeSpeechRequest { return nil }, wantNil: true},
		{name: "no input", modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest { r.Input = nil; return r }, wantNil: true},
		{name: "an empty input", modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest { r.Input.Text = ""; return r }},
		{
			name: "text and ssml both",
			modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest {
				r.Input.Ssml = "<speak>Hi</speak>"
				return r
			},
			wantErr: altshiftErrors.ErrValidationError,
		},
		{name: "no voice", modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest { r.Voice = nil; return r }, wantNil: true},
		{name: "no language code", modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest { r.Voice.LanguageCode = ""; return r }},
		{name: "no audio config", modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest { r.AudioConfig = nil; return r }, wantNil: true},
		{name: "no audio encoding", modify: func(r *SynthesizeSpeechRequest) *SynthesizeSpeechRequest { r.AudioConfig.AudioEncoding = ""; return r }},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			called := false
			client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusOK)
			})

			_, err := client.SynthesizeSpeech(context.Background(), testCase.modify(textRequest("Hello.")))
			switch {
			case err == nil:
				t.Fatal("expected an error")
			case testCase.wantErr != nil:
				if !errors.Is(err, testCase.wantErr) {
					t.Errorf("err = %v, want %v", err, testCase.wantErr)
				}
			case testCase.wantNil:
				if _, ok := errors.AsType[*nil_error.Error](err); !ok {
					t.Errorf("err = %v, want a nil error", err)
				}
			default:
				if _, ok := errors.AsType[*empty_error.Error](err); !ok {
					t.Errorf("err = %v, want an empty error", err)
				}
			}
			if called {
				t.Error("an invalid request was sent")
			}
		})
	}
}

func TestSynthesizeSpeech_CancelledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := NewClient().SynthesizeSpeech(ctx, textRequest("Hello.")); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
