package policies

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/altshiftab/utils_go/pkg/cloud/gws/policies/policies_config"
	"github.com/altshiftab/utils_go/pkg/cloud/gws/policies/types/policy"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
)

// The pages as the API sent them for a filter on 2-step verification and passkeys: the first ending with a
// token though it held fewer than a page, the second the rest. Identifiers are invented.
const (
	firstPage = `{
  "policies": [
    {
      "name": "policies/aaaa1",
      "customer": "customers/C00000000",
      "policyQuery": {
        "query": "entity.org_units.exists(org_unit, org_unit.org_unit_id == orgUnitId('00abc'))",
        "orgUnit": "orgUnits/00abc",
        "sortOrder": 201.00044
      },
      "setting": {"type": "settings/security.two_step_verification_device_trust", "value": {"allowTrustingDevice": false}},
      "type": "ADMIN"
    }
  ],
  "nextPageToken": "page-2"
}`
	secondPage = `{
  "policies": [
    {
      "name": "policies/aaaa2",
      "customer": "customers/C00000000",
      "policyQuery": {
        "query": "entity.org_units.exists(org_unit, org_unit.org_unit_id == orgUnitId('00abc')) && entity.licenses.exists(license, license in ['GOOGLE-IDENTITY'])",
        "orgUnit": "orgUnits/00abc",
        "sortOrder": 100.00005
      },
      "setting": {"type": "settings/security.passkeys_restriction", "value": {"allowedPasskeysType": "ANY_DEVICE_OR_PLATFORM"}},
      "type": "SYSTEM"
    }
  ]
}`
)

func TestList(t *testing.T) {
	t.Parallel()

	const filter = `setting.type.matches(".*security\\.(two_step_verification|passkeys).*")`

	testCases := []struct {
		name   string
		filter string
		// pages maps a page token, "" for the first, to the body served for it.
		pages      map[string]string
		status     int
		wantErr    bool
		wantNames  []string
		wantValues []string
	}{
		{
			name:       "every page read, the filter sent with each",
			filter:     filter,
			pages:      map[string]string{"": firstPage, "page-2": secondPage},
			wantNames:  []string{"policies/aaaa1", "policies/aaaa2"},
			wantValues: []string{`{"allowTrustingDevice": false}`, `{"allowedPasskeysType": "ANY_DEVICE_OR_PLATFORM"}`},
		},
		{
			name:   "an empty page with more to follow",
			filter: filter,
			pages: map[string]string{
				"":        `{"nextPageToken": "page-1b"}`,
				"page-1b": `{"nextPageToken": "page-2", "policies": []}`,
				"page-2":  secondPage,
			},
			wantNames:  []string{"policies/aaaa2"},
			wantValues: []string{`{"allowedPasskeysType": "ANY_DEVICE_OR_PLATFORM"}`},
		},
		{
			name:       "no filter, no filter parameter",
			pages:      map[string]string{"": secondPage},
			wantNames:  []string{"policies/aaaa2"},
			wantValues: []string{`{"allowedPasskeysType": "ANY_DEVICE_OR_PLATFORM"}`},
		},
		{
			name:    "a refusal is an error",
			filter:  filter,
			status:  http.StatusForbidden,
			pages:   map[string]string{"": `{"error": {"code": 403, "status": "PERMISSION_DENIED"}}`},
			wantErr: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var mutex sync.Mutex
			var queries []url.Values
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mutex.Lock()
				queries = append(queries, r.URL.Query())
				mutex.Unlock()

				if r.Method != http.MethodGet || r.URL.Path != "/v1/policies" {
					t.Errorf("request %s %s, want GET /v1/policies", r.Method, r.URL.Path)
				}
				body, ok := testCase.pages[r.URL.Query().Get("pageToken")]
				if !ok {
					t.Errorf("page token %q was never handed out", r.URL.Query().Get("pageToken"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if testCase.status != 0 {
					w.WriteHeader(testCase.status)
				}
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(server.Close)
			baseUrl, err := url.Parse(server.URL)
			if err != nil {
				t.Fatalf("parse url: %v", err)
			}
			client := NewClient(
				policies_config.WithBaseUrl(baseUrl),
				policies_config.WithFetchOptions(fetch_config.WithHttpClient(server.Client())),
			)

			policies, err := client.List(context.Background(), testCase.filter)
			if (err != nil) != testCase.wantErr {
				t.Fatalf("List() error = %v, want an error: %t", err, testCase.wantErr)
			}
			if testCase.wantErr {
				return
			}

			var names, values []string
			for _, p := range policies {
				if p.Setting == nil || p.PolicyQuery == nil {
					t.Fatalf("policy %+v lacks its setting or query", p)
				}
				names = append(names, p.Name)
				values = append(values, string(p.Setting.Value))
			}
			if !slices.Equal(names, testCase.wantNames) {
				t.Errorf("names %q, want %q", names, testCase.wantNames)
			}
			if !slices.Equal(values, testCase.wantValues) {
				t.Errorf("values %q, want %q", values, testCase.wantValues)
			}

			mutex.Lock()
			defer mutex.Unlock()
			if len(queries) != len(testCase.pages) {
				t.Errorf("%d requests, want one per page: %d", len(queries), len(testCase.pages))
			}
			for _, query := range queries {
				if got := query.Get("pageSize"); got != "100" {
					t.Errorf("pageSize %q, want 100", got)
				}
				if got, sent := query.Get("filter"), query.Has("filter"); got != testCase.filter || sent != (testCase.filter != "") {
					t.Errorf("filter %q (sent: %t), want %q", got, sent, testCase.filter)
				}
			}
		})
	}
}

func TestList_Decoded(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(secondPage))
	}))
	t.Cleanup(server.Close)
	baseUrl, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	client := NewClient(
		policies_config.WithBaseUrl(baseUrl),
		policies_config.WithFetchOptions(fetch_config.WithHttpClient(server.Client())),
	)

	policies, err := client.List(context.Background(), "")
	if err != nil || len(policies) != 1 {
		t.Fatalf("List() = %v, %v, want one policy", policies, err)
	}
	want := policy.Policy{
		Name:     "policies/aaaa2",
		Customer: "customers/C00000000",
		PolicyQuery: &policy.PolicyQuery{
			Query:     "entity.org_units.exists(org_unit, org_unit.org_unit_id == orgUnitId('00abc')) && entity.licenses.exists(license, license in ['GOOGLE-IDENTITY'])",
			OrgUnit:   "orgUnits/00abc",
			SortOrder: 100.00005,
		},
		Type: policy.TypeSystem,
	}
	got := policies[0]
	if got.Name != want.Name || got.Customer != want.Customer || got.Type != want.Type || *got.PolicyQuery != *want.PolicyQuery {
		t.Errorf("policy %+v (query %+v), want %+v (query %+v)", got, got.PolicyQuery, want, want.PolicyQuery)
	}
	if got.Setting.Type != "settings/security.passkeys_restriction" {
		t.Errorf("setting type %q", got.Setting.Type)
	}
}

func TestList_CancelledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewClient().List(ctx, ""); err == nil {
		t.Fatal("List() with a cancelled context succeeded")
	}
}
