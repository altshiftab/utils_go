package table_row

import (
	"encoding/json/v2"
	"testing"
)

func TestCellString(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		cell   string
		want   string
		wantOk bool
	}{
		{name: "scalar", cell: `{"v":"1420070400.0"}`, want: "1420070400.0", wantOk: true},
		{name: "empty string", cell: `{"v":""}`, want: "", wantOk: true},
		{name: "null", cell: `{"v":null}`},
		{name: "repeated", cell: `{"v":[{"v":"a"},{"v":"b"}]}`},
		{name: "record", cell: `{"v":{"f":[{"v":"a"}]}}`},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var cell Cell
			if err := json.Unmarshal([]byte(testCase.cell), &cell); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			got, ok := cell.String()
			if got != testCase.want || ok != testCase.wantOk {
				t.Errorf("String() = %q, %t, want %q, %t", got, ok, testCase.want, testCase.wantOk)
			}
		})
	}

	if got, ok := (*Cell)(nil).String(); got != "" || ok {
		t.Errorf("nil cell String() = %q, %t, want none", got, ok)
	}
}
