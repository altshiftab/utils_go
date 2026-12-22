package embed_content_request

import (
	"encoding/json/v2"
	"testing"
)

func TestNewText(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		text     string
		expected string
	}{
		{name: "text", text: "a headline", expected: `{"model":"","content":{"parts":[{"text":"a headline"}]}}`},
		{name: "empty text", text: "", expected: `{"model":"","content":{"parts":[{}]}}`},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			data, err := json.Marshal(NewText(testCase.text))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(data) != testCase.expected {
				t.Errorf("expected %s, got %s", testCase.expected, data)
			}
		})
	}
}
