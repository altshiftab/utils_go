// Package text_to_speech synthesizes speech with Google Cloud Text-to-Speech.
package text_to_speech

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/text_to_speech/text_to_speech_config"
	"github.com/altshiftab/utils_go/pkg/cloud/google_api"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
	altshiftHttpUtils "github.com/altshiftab/utils_go/pkg/http/utils"
)

const Domain = "texttospeech.googleapis.com"

// Scope is the OAuth scope a token for this API needs.
//
// A user credential also needs a quota project to bill: the API refuses one billed to the Cloud SDK's shared project.
// transport.Transport sends the one a credentials file names (x-goog-user-project).
const Scope = "https://www.googleapis.com/auth/cloud-platform"

// The audio encodings an AudioConfig can ask for.
const (
	AudioEncodingLinear16 = "LINEAR16"
	AudioEncodingMp3      = "MP3"
	AudioEncodingOggOpus  = "OGG_OPUS"
	AudioEncodingMulaw    = "MULAW"
	AudioEncodingAlaw     = "ALAW"
)

// MaxInputBytes is the most input a request may hold, in bytes rather than characters.
const MaxInputBytes = 5000

var defaultBaseUrl = &url.URL{
	Scheme: "https",
	Host:   Domain,
}

// SynthesisInput is what to speak: exactly one of plain text, SSML, or markup.
type SynthesisInput struct {
	Text   string `json:"text,omitzero"`
	Ssml   string `json:"ssml,omitzero"`
	Markup string `json:"markup,omitzero"`
}

// VoiceSelectionParams chooses the voice: by its name, or by language and gender.
type VoiceSelectionParams struct {
	LanguageCode string `json:"languageCode"`
	Name         string `json:"name,omitzero"`
	SsmlGender   string `json:"ssmlGender,omitzero"`
}

// AudioConfig says how the audio is to be encoded. The zero value of a field other than AudioEncoding is the API's
// default for it (a speaking rate of 1, no change of pitch or volume, the voice's own sample rate).
type AudioConfig struct {
	AudioEncoding    string   `json:"audioEncoding"`
	SpeakingRate     float64  `json:"speakingRate,omitzero"`
	Pitch            float64  `json:"pitch,omitzero"`
	VolumeGainDb     float64  `json:"volumeGainDb,omitzero"`
	SampleRateHertz  int      `json:"sampleRateHertz,omitzero"`
	EffectsProfileId []string `json:"effectsProfileId,omitzero"`
}

type SynthesizeSpeechRequest struct {
	Input       *SynthesisInput       `json:"input"`
	Voice       *VoiceSelectionParams `json:"voice"`
	AudioConfig *AudioConfig          `json:"audioConfig"`
}

type synthesizeSpeechResponse struct {
	AudioContent string `json:"audioContent"`
}

type Client struct {
	baseUrl *url.URL
	config  *text_to_speech_config.Config
}

func NewClient(options ...text_to_speech_config.Option) *Client {
	config := text_to_speech_config.New(options...)
	baseUrl := config.BaseUrl
	if baseUrl == nil {
		baseUrl = defaultBaseUrl
	}
	u := *baseUrl
	u.Path = "/v1/"

	return &Client{baseUrl: &u, config: config}
}

func validateRequest(request *SynthesizeSpeechRequest) error {
	if request == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("synthesize speech request"))
	}

	input := request.Input
	if input == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("input"))
	}
	given := 0
	for _, source := range []string{input.Text, input.Ssml, input.Markup} {
		if source != "" {
			given++
		}
	}
	switch {
	case given == 0:
		return altshiftErrors.NewWithTrace(empty_error.New("input"))
	case given > 1:
		return altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: the input gives more than one of text, ssml and markup", altshiftErrors.ErrValidationError),
		)
	}

	if request.Voice == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("voice"))
	}
	if request.Voice.LanguageCode == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("language code"))
	}

	if request.AudioConfig == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("audio config"))
	}
	if request.AudioConfig.AudioEncoding == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("audio encoding"))
	}

	return nil
}

// SynthesizeSpeech speaks the request's input, and returns the audio encoded as its audio config asks.
//
// The input is limited to MaxInputBytes, and some voices refuse a single sentence long before that ("This request
// contains sentences that are too long"), so a long text is split by the caller, ideally between sentences.
func (c *Client) SynthesizeSpeech(ctx context.Context, request *SynthesizeSpeechRequest, options ...fetch_config.Option) ([]byte, error) {
	if err := validateRequest(request); err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.Path += "text:synthesize"
	urlString := u.String()

	options = append(append(slices.Clip(c.config.FetchOptions), options...), fetch_config.WithMethod(http.MethodPost))
	_, response, err := altshiftHttpUtils.FetchJsonWithBody[*synthesizeSpeechResponse](ctx, urlString, request, options...)
	if err != nil {
		// The error says only that the status was not 2xx; why (a voice that does not exist, a sentence too long) is
		// in the body, and is what the caller needs to see.
		if message := google_api.ErrorMessage(err); message != "" {
			return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %s: %w", message, err), urlString)
		}
		return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), urlString)
	}
	if response == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("synthesize speech response"))
	}
	if response.AudioContent == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("audio content"))
	}

	audio, err := base64.StdEncoding.DecodeString(response.AudioContent)
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: base64 std encoding decode string (audio content): %w", altshiftErrors.ErrParseError, err),
		)
	}

	return audio, nil
}
