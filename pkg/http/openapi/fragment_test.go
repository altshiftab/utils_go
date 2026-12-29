package openapi

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	openapiErrors "github.com/altshiftab/utils_go/pkg/http/openapi/errors"
	"github.com/altshiftab/utils_go/pkg/http/openapi/openapi_config"
	openapiTypes "github.com/altshiftab/utils_go/pkg/http/openapi/types"
)

const fragmentPath = "/protocol/Users/{id}"

func fragmentOperation(operationId string, schemeName string) *openapiTypes.Operation {
	return &openapiTypes.Operation{
		OperationId: operationId,
		Parameters:  []*openapiTypes.Parameter{{Name: "id", In: "path", Required: true}},
		Responses:   map[string]*openapiTypes.Response{"200": {Description: "The user."}},
		Security:    []map[string][]string{{schemeName: {}}},
	}
}

func testFragment() *openapiTypes.Fragment {
	return &openapiTypes.Fragment{
		Paths:           map[string]*openapiTypes.PathItem{fragmentPath: {Get: fragmentOperation("readUser", "protocolToken")}},
		Schemas:         map[string]any{"ProtocolUser": map[string]any{"type": "object"}},
		SecuritySchemes: map[string]*openapiTypes.SecurityScheme{"protocolToken": {Type: "http", Scheme: "bearer"}},
		Tags:            []*openapiTypes.Tag{{Name: "Protocol"}},
	}
}

func orderEndpoint(schemes ...string) *endpointPkg.Endpoint {
	return &endpointPkg.Endpoint{
		Path:   "/api/order",
		Method: http.MethodGet,
		Hint: &endpointPkg.Hint{
			Documented:        true,
			OutputType:        reflect.TypeFor[testOrder](),
			OutputContentType: contentTypeJson,
			SecuritySchemes:   schemes,
		},
	}
}

func TestGenerateMergesFragments(t *testing.T) {
	t.Parallel()

	fragment := testFragment()
	document, err := Generate([]*endpointPkg.Endpoint{orderEndpoint()}, testOptions(openapi_config.WithFragment(fragment))...)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	added := operationOf(t, document, fragmentPath, http.MethodGet)
	if len(added.Parameters) != 1 || added.Parameters[0].In != "path" {
		t.Errorf("the fragment's path parameter was lost: %v", added.Parameters)
	}
	if want := []map[string][]string{{"protocolToken": {}}}; !reflect.DeepEqual(added.Security, want) {
		t.Errorf("the fragment's operation requires %v, expected %v", added.Security, want)
	}

	// The fragment's scheme is declared, and neither the endpoints nor the document's default take it.
	want := []map[string][]string{{"session": {}}}
	if operation := operationOf(t, document, "/api/order", http.MethodGet); !reflect.DeepEqual(operation.Security, want) {
		t.Errorf("the endpoint requires %v, expected %v", operation.Security, want)
	}
	if !reflect.DeepEqual(document.Security, want) {
		t.Errorf("the document requires %v, expected %v", document.Security, want)
	}
	if _, ok := document.Components.SecuritySchemes["protocolToken"]; !ok {
		t.Error("the fragment's security scheme is not declared")
	}
	if _, ok := document.Components.Schemas["ProtocolUser"]; !ok {
		t.Error("the fragment's schema is missing")
	}
	if len(document.Tags) != 1 || document.Tags[0].Name != "Protocol" {
		t.Errorf("unexpected tags: %v", document.Tags)
	}

	if !reflect.DeepEqual(fragment, testFragment()) {
		t.Error("the merge changed the fragment")
	}
}

func TestGenerateRefusesFragments(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		options []openapi_config.Option
		change  func(fragment *openapiTypes.Fragment)
		want    error
	}{
		{
			name: "a method at a path an endpoint is served at",
			change: func(fragment *openapiTypes.Fragment) {
				fragment.Paths = map[string]*openapiTypes.PathItem{"/api/order": {Get: fragmentOperation("other", "protocolToken")}}
			},
			want: openapiErrors.ErrFragmentConflict,
		},
		{
			name: "an operation id an endpoint has",
			change: func(fragment *openapiTypes.Fragment) {
				fragment.Paths[fragmentPath].Get.OperationId = "getOrder"
			},
			want: openapiErrors.ErrDuplicateOperationId,
		},
		{
			name: "a schema an endpoint's type is written as",
			change: func(fragment *openapiTypes.Fragment) {
				fragment.Schemas = map[string]any{"testOrder": map[string]any{}, "TestOrder": map[string]any{}}
			},
			want: openapiErrors.ErrFragmentConflict,
		},
		{
			name: "a schema the document writes itself",
			change: func(fragment *openapiTypes.Fragment) {
				fragment.Schemas = map[string]any{ProblemDetailSchemaName: map[string]any{}}
			},
			want: openapiErrors.ErrFragmentConflict,
		},
		{
			name: "a scheme the document declares",
			change: func(fragment *openapiTypes.Fragment) {
				fragment.SecuritySchemes["session"] = &openapiTypes.SecurityScheme{Type: "http"}
			},
			want: openapiErrors.ErrFragmentConflict,
		},
		{
			name:    "a tag the document has",
			options: []openapi_config.Option{openapi_config.WithTag("Protocol", "")},
			change:  func(*openapiTypes.Fragment) {},
			want:    openapiErrors.ErrFragmentConflict,
		},
		{
			name:   "a scheme declared nowhere",
			change: func(fragment *openapiTypes.Fragment) { fragment.SecuritySchemes = nil },
			want:   openapiErrors.ErrUnknownSecurityScheme,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			fragment := testFragment()
			testCase.change(fragment)

			_, err := Generate(
				[]*endpointPkg.Endpoint{orderEndpoint()},
				testOptions(append(testCase.options, openapi_config.WithFragment(fragment))...)...,
			)
			if !errors.Is(err, testCase.want) {
				t.Errorf("got %v, expected %v", err, testCase.want)
			}
		})
	}

	t.Run("no fragment", func(t *testing.T) {
		t.Parallel()

		if _, err := Generate(nil, testOptions(openapi_config.WithFragment(nil))...); err == nil {
			t.Error("a nil fragment was accepted")
		}
	})
}

func TestGenerateOperationSecuritySchemes(t *testing.T) {
	t.Parallel()

	assertion := openapi_config.WithOperationSecurityScheme("assertion", &openapiTypes.SecurityScheme{Type: "http", Scheme: "bearer"})
	public := orderEndpoint("assertion")
	public.Public = true

	testCases := []struct {
		name     string
		endpoint *endpointPkg.Endpoint
		options  []openapi_config.Option
		want     []map[string][]string
		wantErr  error
	}{
		{
			name:     "an endpoint naming none takes the document's alone",
			endpoint: orderEndpoint(),
			options:  []openapi_config.Option{assertion},
			want:     []map[string][]string{{"session": {}}},
		},
		{
			name:     "an endpoint naming one takes it alone",
			endpoint: orderEndpoint("assertion"),
			options:  []openapi_config.Option{assertion},
			want:     []map[string][]string{{"assertion": {}}},
		},
		{
			name:     "a public endpoint naming one needs it",
			endpoint: public,
			options:  []openapi_config.Option{assertion},
			want:     []map[string][]string{{"assertion": {}}},
		},
		{
			name:     "a scheme declared nowhere",
			endpoint: orderEndpoint("assertion"),
			wantErr:  openapiErrors.ErrUnknownSecurityScheme,
		},
		{
			name:     "a scheme declared both ways",
			endpoint: orderEndpoint(),
			options:  []openapi_config.Option{openapi_config.WithOperationSecurityScheme("session", &openapiTypes.SecurityScheme{})},
			wantErr:  openapiErrors.ErrFragmentConflict,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			document, err := Generate([]*endpointPkg.Endpoint{testCase.endpoint}, testOptions(testCase.options...)...)
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("got %v, expected %v", err, testCase.wantErr)
			}
			if testCase.wantErr != nil {
				return
			}

			if operation := operationOf(t, document, "/api/order", http.MethodGet); !reflect.DeepEqual(operation.Security, testCase.want) {
				t.Errorf("the operation requires %v, expected %v", operation.Security, testCase.want)
			}
			if want := []map[string][]string{{"session": {}}}; !reflect.DeepEqual(document.Security, want) {
				t.Errorf("the document requires %v, expected %v", document.Security, want)
			}
		})
	}
}
