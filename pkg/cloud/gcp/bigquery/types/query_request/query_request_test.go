package query_request

import (
	"encoding/json/v2"
	"testing"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/query_parameter"
)

func TestNewStandardSql(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		parameters []*query_parameter.Parameter
		want       string
	}{
		{
			name: "no parameters",
			want: `{"query":"SELECT 1","useLegacySql":false}`,
		},
		{
			name:       "named parameters",
			parameters: []*query_parameter.Parameter{query_parameter.NewString("a", "b")},
			want: `{"query":"SELECT 1","useLegacySql":false,"parameterMode":"NAMED",` +
				`"queryParameters":[{"name":"a","parameterType":{"type":"STRING"},"parameterValue":{"value":"b"}}]}`,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := json.Marshal(NewStandardSql("SELECT 1", testCase.parameters...))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(got) != testCase.want {
				t.Errorf("marshalled = %s, want %s", got, testCase.want)
			}
		})
	}
}
