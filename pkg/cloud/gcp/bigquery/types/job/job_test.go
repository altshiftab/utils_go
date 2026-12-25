package job

import (
	"encoding/json/v2"
	"testing"
)

func TestBytesBilled(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		job  string
		want int64
	}{
		{
			name: "a query",
			job: `{"id":"test-proj:US.job-1","user_email":"user@example.com","configuration":{"jobType":"QUERY"},` +
				`"statistics":{"creationTime":"1798200000000","query":{"totalBytesBilled":"132069195776"}}}`,
			want: 132_069_195_776,
		},
		{name: "a query answered from the cache", job: `{"statistics":{"query":{"cacheHit":true}}}`},
		{name: "a load job", job: `{"configuration":{"jobType":"LOAD"},"statistics":{"creationTime":"1798200000000"}}`},
		{name: "no statistics", job: `{"id":"test-proj:US.job-1"}`},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var job Job
			if err := json.Unmarshal([]byte(testCase.job), &job); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := job.BytesBilled(); got != testCase.want {
				t.Errorf("BytesBilled() = %d, want %d", got, testCase.want)
			}
		})
	}

	if got := (*Job)(nil).BytesBilled(); got != 0 {
		t.Errorf("nil job BytesBilled() = %d, want 0", got)
	}
}
