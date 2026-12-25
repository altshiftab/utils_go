package query_parameter

import (
	"encoding/json/v2"
	"testing"
)

func TestNewString(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		parameter string
		value     string
		want      string
	}{
		{
			name:      "value",
			parameter: "pattern",
			value:     `@example\.com$`,
			want:      `{"name":"pattern","parameterType":{"type":"STRING"},"parameterValue":{"value":"@example\\.com$"}}`,
		},
		{
			name:      "empty value is still sent",
			parameter: "pattern",
			want:      `{"name":"pattern","parameterType":{"type":"STRING"},"parameterValue":{"value":""}}`,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := json.Marshal(NewString(testCase.parameter, testCase.value))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(got) != testCase.want {
				t.Errorf("marshalled = %s, want %s", got, testCase.want)
			}
		})
	}
}
