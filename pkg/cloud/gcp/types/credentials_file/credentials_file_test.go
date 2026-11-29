package credentials_file

import (
	"net/http"
	"reflect"
	"testing"
)

func TestQuotaProjectHeader(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		file     *File
		expected http.Header
	}{
		{name: "nil file", file: nil, expected: nil},
		{name: "no quota project", file: &File{Type: "authorized_user"}, expected: nil},
		{
			name:     "a quota project",
			file:     &File{Type: "authorized_user", QuotaProjectID: "example-project"},
			expected: http.Header{"X-Goog-User-Project": []string{"example-project"}},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := testCase.file.QuotaProjectHeader(); !reflect.DeepEqual(got, testCase.expected) {
				t.Errorf("QuotaProjectHeader() = %v, want %v", got, testCase.expected)
			}
		})
	}
}
