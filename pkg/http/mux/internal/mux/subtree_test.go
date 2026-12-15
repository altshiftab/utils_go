package mux

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
)

func TestGetEndpoint_Subtree(t *testing.T) {
	t.Parallel()

	scimGet := &endpointPkg.Endpoint{Path: "/scim/v2", Method: http.MethodGet, Subtree: true}
	scimPost := &endpointPkg.Endpoint{Path: "/scim/v2", Method: http.MethodPost, Subtree: true}
	// Registered at the subtree's own path without claiming the subtree.
	scimPut := &endpointPkg.Endpoint{Path: "/scim/v2", Method: http.MethodPut}
	// An exact endpoint inside the subtree.
	usersExact := &endpointPkg.Endpoint{Path: "/scim/v2/Users", Method: http.MethodGet}
	// A nested subtree, registered with a trailing slash.
	groupsGet := &endpointPkg.Endpoint{Path: "/scim/v2/Groups/", Method: http.MethodGet, Subtree: true}
	// An exact endpoint whose path is a prefix of the subtree, which claims nothing below it.
	scimExact := &endpointPkg.Endpoint{Path: "/scim", Method: http.MethodGet}
	rootGet := &endpointPkg.Endpoint{Path: "/", Method: http.MethodGet, Subtree: true}

	specMap := map[string]map[string]*endpointPkg.Endpoint{
		"/scim/v2":         {http.MethodGet: scimGet, http.MethodPost: scimPost, http.MethodPut: scimPut},
		"/scim/v2/Users":   {http.MethodGet: usersExact},
		"/scim/v2/Groups/": {http.MethodGet: groupsGet},
		"/scim":            {http.MethodGet: scimExact},
	}
	withRoot := map[string]map[string]*endpointPkg.Endpoint{
		"/":        {http.MethodGet: rootGet},
		"/scim/v2": {http.MethodGet: scimGet},
	}

	testCases := []struct {
		name         string
		specMap      map[string]map[string]*endpointPkg.Endpoint
		method       string
		path         string
		wantEndpoint *endpointPkg.Endpoint
		wantMethods  []string
		wantNotFound bool
	}{
		{name: "subtree root", specMap: specMap, method: http.MethodGet, path: "/scim/v2", wantEndpoint: scimGet},
		{name: "subtree root, non-subtree method", specMap: specMap, method: http.MethodPut, path: "/scim/v2", wantEndpoint: scimPut},
		{name: "below the root", specMap: specMap, method: http.MethodGet, path: "/scim/v2/Users/1", wantEndpoint: scimGet},
		{name: "below the root, other method", specMap: specMap, method: http.MethodPost, path: "/scim/v2/Schemas", wantEndpoint: scimPost},
		{name: "HEAD below the root is GET", specMap: specMap, method: http.MethodHead, path: "/scim/v2/Users/1", wantEndpoint: scimGet},
		{name: "trailing slash on the root", specMap: specMap, method: http.MethodGet, path: "/scim/v2/", wantEndpoint: scimGet},
		{name: "deep below the root", specMap: specMap, method: http.MethodGet, path: "/scim/v2/a/b/c/d", wantEndpoint: scimGet},
		{name: "exact path inside the subtree wins", specMap: specMap, method: http.MethodGet, path: "/scim/v2/Users", wantEndpoint: usersExact},
		{
			name:        "exact path inside the subtree keeps its own methods",
			specMap:     specMap,
			method:      http.MethodPost,
			path:        "/scim/v2/Users",
			wantMethods: []string{http.MethodGet},
		},
		{
			name:        "the subtree's non-subtree endpoints take no part below it",
			specMap:     specMap,
			method:      http.MethodPut,
			path:        "/scim/v2/Users/1",
			wantMethods: []string{http.MethodGet, http.MethodPost},
		},
		{name: "longest prefix wins", specMap: specMap, method: http.MethodGet, path: "/scim/v2/Groups/1", wantEndpoint: groupsGet},
		{
			name:        "a method the longest prefix lacks is not passed to a shorter one",
			specMap:     specMap,
			method:      http.MethodPost,
			path:        "/scim/v2/Groups/1",
			wantMethods: []string{http.MethodGet},
		},
		{name: "trailing-slash registration claims its bare path's subtree", specMap: specMap, method: http.MethodGet, path: "/scim/v2/Groups/1/members", wantEndpoint: groupsGet},
		{name: "not on a segment boundary", specMap: specMap, method: http.MethodGet, path: "/scim/v2x", wantNotFound: true},
		{name: "not on a segment boundary below", specMap: specMap, method: http.MethodGet, path: "/scim/v2x/Users", wantNotFound: true},
		{name: "exact endpoint claims nothing below it", specMap: specMap, method: http.MethodGet, path: "/scim/v1", wantNotFound: true},
		{name: "unrelated path", specMap: specMap, method: http.MethodGet, path: "/other", wantNotFound: true},
		{name: "root subtree claims everything", specMap: withRoot, method: http.MethodGet, path: "/other/thing", wantEndpoint: rootGet},
		{name: "a longer subtree beats the root", specMap: withRoot, method: http.MethodGet, path: "/scim/v2/Users", wantEndpoint: scimGet},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(t.Context(), testCase.method, testCase.path, nil)
			endpoint, methodMap, responseError := GetEndpoint(testCase.specMap, request)

			if testCase.wantNotFound {
				if responseError == nil || responseError.ProblemDetail == nil || responseError.ProblemDetail.Status != http.StatusNotFound {
					t.Fatalf("expected 404, got %#v", responseError)
				}
				return
			}
			if responseError != nil {
				t.Fatalf("unexpected error: %#v", responseError)
			}

			if endpoint != testCase.wantEndpoint {
				t.Fatalf("got endpoint %#v, want %#v", endpoint, testCase.wantEndpoint)
			}

			if testCase.wantMethods != nil {
				var methods []string
				for method := range methodMap {
					methods = append(methods, method)
				}
				slices.Sort(methods)
				if !slices.Equal(methods, testCase.wantMethods) {
					t.Fatalf("got methods %v, want %v", methods, testCase.wantMethods)
				}
			}
		})
	}
}

func TestSubtreeEndpoints_Empty(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		path string
	}{
		{name: "empty path", path: ""},
		{name: "no slash", path: "scim"},
		{name: "nil endpoint is skipped", path: "/x"},
	}

	specMap := map[string]map[string]*endpointPkg.Endpoint{
		"/": {http.MethodGet: nil},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if methodMap := subtreeEndpoints(specMap, testCase.path); methodMap != nil {
				t.Fatalf("expected nil, got %#v", methodMap)
			}
		})
	}
}
