package service

import (
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/service/service_config"
)

// How much of a response's body the mux keeps is the service's option, and all of it by default.
func TestNewMaxStoredResponseBodySize(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		options  []service_config.Option
		expected int
	}{
		{name: "by default, all of it", expected: 0},
		{name: "bounded", options: []service_config.Option{service_config.WithMaxStoredResponseBodySize(4096)}, expected: 4096},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			options := append(
				[]service_config.Option{
					service_config.WithEndpoints(noContentEndpoint()),
					service_config.WithHost("example.com"),
				},
				testCase.options...,
			)
			service, err := New(options...)
			if err != nil {
				t.Fatalf("new: %v", err)
			}
			if service.Mux == nil {
				t.Fatal("no mux")
			}
			if got := service.Mux.MaxStoredResponseBodySize; got != testCase.expected {
				t.Errorf("MaxStoredResponseBodySize = %d, want %d", got, testCase.expected)
			}
		})
	}
}
