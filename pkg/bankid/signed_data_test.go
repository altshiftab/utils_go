package bankid

import (
	"bytes"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	bankidTesting "github.com/altshiftab/utils_go/pkg/bankid/testing"
)

func TestReadSignedData(t *testing.T) {
	t.Parallel()

	const visible = "Jag samtycker till bakgrundskontrollen.\nDokumentets fingeravtryck: 3f2a"
	nonVisible := []byte(`{"version":1,"document_sha256":"3f2a"}`)

	// raw makes a signature of the XML as given, for the shapes the builder will not make.
	raw := func(document string) string {
		return base64.StdEncoding.EncodeToString([]byte(document))
	}
	encoded := base64.StdEncoding.EncodeToString

	testCases := []struct {
		name      string
		signature string
		want      *SignedData
		wantErr   bool
	}{
		{
			name:      "visible and non-visible data",
			signature: bankidTesting.Signature(t, visible, UserVisibleDataFormatSimpleMarkdownV1, nonVisible),
			want:      &SignedData{UserVisibleData: visible, UserVisibleDataFormat: UserVisibleDataFormatSimpleMarkdownV1, UserNonVisibleData: nonVisible},
		},
		{
			name:      "visible data alone, in no format",
			signature: bankidTesting.Signature(t, visible, "", nil),
			want:      &SignedData{UserVisibleData: visible},
		},
		{
			name:      "an identification without either",
			signature: bankidTesting.Signature(t, "", "", nil),
			want:      &SignedData{},
		},
		{name: "no signature", wantErr: true},
		{name: "not base64", signature: "not base64!", wantErr: true},
		{name: "not xml", signature: raw("not xml"), wantErr: true},
		{
			name:      "not an xml signature",
			signature: raw(`<Signature><Object><bankIdSignedData Id="bidSignedData"/></Object></Signature>`),
			wantErr:   true,
		},
		{
			name: "two signed data elements",
			signature: raw(`<Signature xmlns="http://www.w3.org/2000/09/xmldsig#"><Object>` +
				`<bankIdSignedData Id="bidSignedData"><usrVisibleData charset="UTF-8">` + encoded([]byte("signed")) + `</usrVisibleData></bankIdSignedData></Object>` +
				`<Object><bankIdSignedData Id="bidSignedData"><usrVisibleData charset="UTF-8">` + encoded([]byte("not signed")) + `</usrVisibleData></bankIdSignedData>` +
				`</Object></Signature>`),
			wantErr: true,
		},
		{
			name:      "a signed data element of another id",
			signature: raw(`<Signature xmlns="http://www.w3.org/2000/09/xmldsig#"><Object><bankIdSignedData Id="other"/></Object></Signature>`),
			wantErr:   true,
		},
		{
			name: "two visible data elements",
			signature: raw(`<Signature xmlns="http://www.w3.org/2000/09/xmldsig#"><Object><bankIdSignedData Id="bidSignedData">` +
				`<usrVisibleData charset="UTF-8">` + encoded([]byte("one")) + `</usrVisibleData><usrVisibleData charset="UTF-8">` + encoded([]byte("two")) + `</usrVisibleData>` +
				`</bankIdSignedData></Object></Signature>`),
			wantErr: true,
		},
		{
			name: "another charset",
			signature: raw(`<Signature xmlns="http://www.w3.org/2000/09/xmldsig#"><Object><bankIdSignedData Id="bidSignedData">` +
				`<usrVisibleData charset="ISO-8859-1">` + encoded([]byte("text")) + `</usrVisibleData></bankIdSignedData></Object></Signature>`),
			wantErr: true,
		},
		{
			name: "visible data not base64",
			signature: raw(`<Signature xmlns="http://www.w3.org/2000/09/xmldsig#"><Object><bankIdSignedData Id="bidSignedData">` +
				`<usrVisibleData charset="UTF-8">not base64!</usrVisibleData></bankIdSignedData></Object></Signature>`),
			wantErr: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := ReadSignedData(testCase.signature)
			if testCase.wantErr {
				if err == nil {
					t.Errorf("%s: ReadSignedData() = %+v, want an error", testCase.name, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: ReadSignedData() error = %v", testCase.name, err)
			}
			if got.UserVisibleData != testCase.want.UserVisibleData ||
				got.UserVisibleDataFormat != testCase.want.UserVisibleDataFormat ||
				!bytes.Equal(got.UserNonVisibleData, testCase.want.UserNonVisibleData) {
				t.Errorf("%s: ReadSignedData() = %+v, want %+v", testCase.name, got, testCase.want)
			}
		})
	}
}

func TestOcspProducedAt(t *testing.T) {
	t.Parallel()

	producedAt := time.Date(2026, 12, 21, 13, 4, 5, 0, time.FixedZone("CET", 3600))

	der := func(value any) string {
		data, err := asn1.Marshal(value)
		if err != nil {
			t.Fatalf("asn1 marshal: %v", err)
		}
		return base64.StdEncoding.EncodeToString(data)
	}
	type responseBytes struct {
		Type     asn1.ObjectIdentifier
		Response []byte
	}
	type response struct {
		Status asn1.Enumerated
		Bytes  responseBytes `asn1:"explicit,tag:0"`
	}
	valid, err := base64.StdEncoding.DecodeString(bankidTesting.OcspResponse(t, producedAt))
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}

	testCases := []struct {
		name     string
		response string
		want     time.Time
		wantErr  bool
	}{
		{name: "a basic response", response: bankidTesting.OcspResponse(t, producedAt), want: producedAt.UTC()},
		{name: "no response", wantErr: true},
		{name: "not base64", response: "not base64!", wantErr: true},
		{name: "not der", response: base64.StdEncoding.EncodeToString([]byte("not der")), wantErr: true},
		{name: "trailing data", response: base64.StdEncoding.EncodeToString(append(bytes.Clone(valid), 0)), wantErr: true},
		// tryLater(3), with no response bytes, RFC 6960 4.2.1.
		{name: "not successful", response: der(struct{ Status asn1.Enumerated }{Status: 3}), wantErr: true},
		{
			name:     "not a basic response",
			response: der(response{Bytes: responseBytes{Type: asn1.ObjectIdentifier{1, 2, 3}, Response: []byte{5, 0}}}),
			wantErr:  true,
		},
		{
			name:     "a basic response that is not der",
			response: der(response{Bytes: responseBytes{Type: idPkixOcspBasic, Response: []byte("not der")}}),
			wantErr:  true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := OcspProducedAt(testCase.response)
			if testCase.wantErr {
				if err == nil {
					t.Errorf("%s: OcspProducedAt() = %v, want an error", testCase.name, got)
				} else if testCase.response != "" && !errors.Is(err, ErrBadSignature) {
					t.Errorf("%s: OcspProducedAt() error = %v, want %v", testCase.name, err, ErrBadSignature)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: OcspProducedAt() error = %v", testCase.name, err)
			}
			if !got.Equal(testCase.want) || got.Location() != time.UTC {
				t.Errorf("%s: OcspProducedAt() = %v, want %v", testCase.name, got, testCase.want)
			}
		})
	}
}
