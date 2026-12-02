package client_code_generation

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
)

type uploadInput struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type uploadOutput struct {
	Id string `json:"id"`
}

type coseUploadDocument struct {
	FileName string `json:"file_name"`
	Content  []byte `json:"content"`
}

type coseUploadInput struct {
	Name      string                `json:"name"`
	Documents []*coseUploadDocument `json:"documents,omitzero"`
}

func TestRenderMultipartFormData(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "multipart/form-data",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[uploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	if !strings.Contains(output, "input: FormData") {
		t.Errorf("expected FormData input parameter, got:\n%s", output)
	}

	if strings.Contains(output, `"Content-Type":`) {
		t.Errorf("expected no Content-Type header for multipart/form-data, got:\n%s", output)
	}

	if strings.Contains(output, "UploadInput") {
		t.Errorf("expected no generated interface for the multipart input type, got:\n%s", output)
	}

	if !strings.Contains(output, "const data = input;") {
		t.Errorf("expected FormData body passthrough, got:\n%s", output)
	}

	if !strings.Contains(output, "body: data,") {
		t.Errorf("expected body to be set, got:\n%s", output)
	}
}

func TestRenderUrlEncodedFormData(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/x-www-form-urlencoded",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[uploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	if !strings.Contains(output, "input: URLSearchParams") {
		t.Errorf("expected URLSearchParams input parameter, got:\n%s", output)
	}

	if strings.Contains(output, `"Content-Type":`) {
		t.Errorf("expected no Content-Type header for application/x-www-form-urlencoded, got:\n%s", output)
	}

	if strings.Contains(output, "UploadInput") {
		t.Errorf("expected no generated interface for the form input type, got:\n%s", output)
	}

	if !strings.Contains(output, "const data = input;") {
		t.Errorf("expected URLSearchParams body passthrough, got:\n%s", output)
	}
}

func TestRenderJson(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/json",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[uploadOutput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	if !strings.Contains(output, `"Content-Type": "application/json",`) {
		t.Errorf("expected Content-Type header for application/json, got:\n%s", output)
	}

	if !strings.Contains(output, "JSON.stringify(input)") {
		t.Errorf("expected JSON body serialization, got:\n%s", output)
	}
}

// A plain CBOR body is encoded by the generated client. It was not, once: the
// content type said CBOR and the body was the object, which the encoder beside
// it would have turned into bytes had anything asked it to.
func TestRenderCbor(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/cbor",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[coseUploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	for _, expected := range []string{
		`import {encode as cborEncode} from "@altshiftab/utils/cbor";`,
		"input: CoseUploadInput",
		"const data = cborEncode(input);",
		`"Content-Type": "application/cbor",`,
		"body: data,",
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("expected output to contain %q, got:\n%s", expected, output)
		}
	}

	// Nothing here is signed or encrypted, so neither apparatus is imported.
	for _, unexpected := range []string{
		`from "@altshiftab/utils/cose"`,
		`from "jose"`,
		"serverJwk",
	} {
		if strings.Contains(output, unexpected) {
			t.Errorf("expected no %q for a plain cbor client, got:\n%s", unexpected, output)
		}
	}
}

func TestRenderCose(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/cose",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[coseUploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	for _, expected := range []string{
		`import {encode as cborEncode} from "@altshiftab/utils/cbor";`,
		`import {encrypt as coseEncrypt} from "@altshiftab/utils/cose";`,
		"input: CoseUploadInput",
		"serverJwk: JsonWebKey & {kid?: string}",
		"content: Uint8Array;",
		"const data = await coseEncrypt(cborEncode(input), serverPublicKey, {",
		`contentType: "application/cbor",`,
		"keyIdentifier: new TextEncoder().encode(serverJwk.kid),",
		`"Content-Type": "application/cose",`,
		"body: data,",
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("expected output to contain %q, got:\n%s", expected, output)
		}
	}

	if strings.Contains(output, `from "jose"`) {
		t.Errorf("expected no jose import for a cose-only client, got:\n%s", output)
	}
}

func TestRenderJose(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/jose",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[uploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	for _, expected := range []string{
		`from "jose"`,
		"serverJwk: JWK",
		"new CompactEncrypt(new TextEncoder().encode(JSON.stringify(input)))",
		`"Content-Type": "application/jose",`,
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("expected output to contain %q, got:\n%s", expected, output)
		}
	}

	if strings.Contains(output, "@altshiftab/utils/cose") {
		t.Errorf("expected no cose import for a jose-only client, got:\n%s", output)
	}
}

func TestRenderCoseBodylessMethod(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "GET",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/cose",
			},
		},
	}

	if _, err := Render(endpoints, nil); err == nil {
		t.Error("expected an error for application/cose with a body-less method")
	}
}

func TestRenderCoseOutputUnsupported(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/cose",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[coseUploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/cose",
			},
		},
	}

	if _, err := Render(endpoints, nil); err == nil {
		t.Error("expected an error for an application/cose output content type")
	}
}

type documentInput struct {
	Id   string `json:"id"`
	Name string `json:"name"`
}

func TestRenderBinaryOutput(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "GET",
			Path:   "/api/document",
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[documentInput](),
				OutputContentType: "application/pdf",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	for _, expected := range []string{
		`import {BadStatusCodeError} from "@altshiftab/utils/http/errors";`,
		`import {fetchEx, fetchWithRequest} from "@altshiftab/utils/http/utils";`,
		"input: DocumentInput",
		"): Promise<Blob> {",
		"const {response} = await fetchWithRequest(request, {skipReadResponseBody: true, skipErrorOnStatusCode: true});",
		`throw new BadStatusCodeError(response.status, {request, requestBody: "", response, responseBody});`,
		`if (contentType != "application/pdf") {`,
		"return await response.blob();",
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("expected output to contain %q, got:\n%s", expected, output)
		}
	}

	// The body must never be read as text for a binary endpoint.
	if strings.Contains(output, "responseText") {
		t.Errorf("expected no text body handling for a binary endpoint, got:\n%s", output)
	}
}

func TestRenderNoBinaryImportsWithoutBinaryOutput(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "POST",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "application/json",
			},
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[uploadInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/json",
			},
		},
	}

	output, err := Render(endpoints, nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	for _, unexpected := range []string{"fetchWithRequest", "BadStatusCodeError"} {
		if strings.Contains(output, unexpected) {
			t.Errorf("expected output to not contain %q, got:\n%s", unexpected, output)
		}
	}
}

func TestRenderBinaryOutputWithOutputType(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "GET",
			Path:   "/api/document",
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[documentInput](),
				OutputType:        reflect.TypeFor[uploadOutput](),
				OutputContentType: "application/pdf",
			},
		},
	}

	if _, err := Render(endpoints, nil); err == nil {
		t.Error("expected an error for an output type combined with a binary output content type")
	}
}

func TestRenderBinaryOutputOptional(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "GET",
			Path:   "/api/document",
			Hint: &endpointPkg.Hint{
				InputType:         reflect.TypeFor[documentInput](),
				OutputContentType: "application/pdf",
				OutputOptional:    true,
			},
		},
	}

	if _, err := Render(endpoints, nil); err == nil {
		t.Error("expected an error for optional output combined with a binary output content type")
	}
}

func TestRenderMultipartFormDataBodylessMethod(t *testing.T) {
	t.Parallel()

	endpoints := []*endpointPkg.Endpoint{
		{
			Method: "GET",
			Path:   "/api/upload",
			BodyLoader: &body_loader.Loader{
				ContentType: "multipart/form-data",
			},
		},
	}

	if _, err := Render(endpoints, nil); err == nil {
		t.Error("expected an error for multipart/form-data with a body-less method")
	}
}

func TestRenderBaseUrl(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		baseUrl  string
		expected string
	}{
		{name: "no base url", expected: `new URL("/api/items"`},
		{name: "a bare origin", baseUrl: "https://api.example.com", expected: `new URL("https://api.example.com/api/items"`},
		{name: "a base path with a trailing slash", baseUrl: "https://api.example.com/v1/", expected: `new URL("https://api.example.com/v1/api/items"`},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var baseUrl *url.URL
			if testCase.baseUrl != "" {
				parsed, err := url.Parse(testCase.baseUrl)
				if err != nil {
					t.Fatalf("%s: url parse: %v", testCase.name, err)
				}
				baseUrl = parsed
			}

			endpoints := []*endpointPkg.Endpoint{
				{
					Method: "GET",
					Path:   "/api/items",
					Hint: &endpointPkg.Hint{
						OutputType:        reflect.TypeFor[uploadOutput](),
						OutputContentType: "application/json",
					},
				},
			}

			output, err := Render(endpoints, baseUrl)
			if err != nil {
				t.Fatalf("%s: render: %v", testCase.name, err)
			}
			if !strings.Contains(output, testCase.expected) {
				t.Errorf("%s: expected %s, got:\n%s", testCase.name, testCase.expected, output)
			}
		})
	}
}

// accountEndpoint and customerEndpoint take URL inputs of the same name, each declared in a scope of its own, as two
// packages' would be: the second to be declared is numbered.
func accountEndpoint() *endpointPkg.Endpoint {
	type urlInput struct {
		AccountId string `json:"account_id"`
	}
	type account struct {
		Name string `json:"name"`
	}
	return &endpointPkg.Endpoint{
		Method: "GET",
		Path:   "/api/account",
		Hint: &endpointPkg.Hint{
			UrlInputType:      reflect.TypeFor[urlInput](),
			OutputType:        reflect.TypeFor[account](),
			OutputContentType: "application/json",
		},
	}
}

func customerEndpoint() *endpointPkg.Endpoint {
	type urlInput struct {
		CustomerId string `json:"customer_id"`
	}
	type customer struct {
		Name string `json:"name"`
	}
	return &endpointPkg.Endpoint{
		Method: "GET",
		Path:   "/api/customer",
		Hint: &endpointPkg.Hint{
			UrlInputType:      reflect.TypeFor[urlInput](),
			OutputType:        reflect.TypeFor[customer](),
			OutputContentType: "application/json",
		},
	}
}

// The declarations, and which of two types of one name is numbered, follow the order the endpoints are given in, the
// same run after run. The types were once gathered in a map, whose order is drawn afresh each time it is ranged over,
// so the output changed from one run to the next, and UrlInput2 was one endpoint's input or the other's.
func TestRenderOrder(t *testing.T) {
	t.Parallel()

	account, customer := accountEndpoint(), customerEndpoint()

	testCases := []struct {
		name                 string
		endpoints            []*endpointPkg.Endpoint
		expectedDeclarations []string
		expectedSignatures   []string
	}{
		{
			name:      "account first",
			endpoints: []*endpointPkg.Endpoint{account, customer},
			expectedDeclarations: []string{
				"export interface UrlInput {\n\taccount_id: string;",
				"export interface Account {",
				"export interface UrlInput2 {\n\tcustomer_id: string;",
				"export interface Customer {",
			},
			expectedSignatures: []string{"(urlInput: UrlInput): Promise<Account>", "(urlInput: UrlInput2): Promise<Customer>"},
		},
		{
			name:      "customer first",
			endpoints: []*endpointPkg.Endpoint{customer, account},
			expectedDeclarations: []string{
				"export interface UrlInput {\n\tcustomer_id: string;",
				"export interface Customer {",
				"export interface UrlInput2 {\n\taccount_id: string;",
				"export interface Account {",
			},
			expectedSignatures: []string{"(urlInput: UrlInput2): Promise<Account>", "(urlInput: UrlInput): Promise<Customer>"},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			output, err := Render(testCase.endpoints, nil)
			if err != nil {
				t.Fatalf("render: %v", err)
			}

			position := 0
			for _, declaration := range testCase.expectedDeclarations {
				index := strings.Index(output[position:], declaration)
				if index < 0 {
					t.Fatalf("expected %q after the declarations before it, got:\n%s", declaration, output)
				}
				position += index + len(declaration)
			}
			for _, signature := range testCase.expectedSignatures {
				if !strings.Contains(output, signature) {
					t.Errorf("expected %q, got:\n%s", signature, output)
				}
			}

			// A map's order agreeing with the endpoints' twenty times over would be chance.
			for range 20 {
				again, err := Render(testCase.endpoints, nil)
				if err != nil {
					t.Fatalf("render: %v", err)
				}
				if again != output {
					t.Fatalf("expected the same output on every render, got:\n%s\nthen:\n%s", output, again)
				}
			}
		})
	}
}
