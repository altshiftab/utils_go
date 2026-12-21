package testing_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/altshiftab/utils_go/pkg/bankid"
	bankidTesting "github.com/altshiftab/utils_go/pkg/bankid/testing"
)

// TestCompleteCollect collects a completion from the fake API through the real client, and reads its
// signature and OCSP response back, so that what the package builds stays what package bankid reads.
func TestCompleteCollect(t *testing.T) {
	t.Parallel()

	const orderRef = "131daac9-16c6-4618-beb0-365768f37288"
	producedAt := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	completion := &bankidTesting.Completion{
		// Skatteverket's test series: a serial number of 980-999.
		PersonalNumber: "199001019802",
		GivenName:      "Testa",
		Surname:        "Testsson",
		IpAddress:      "192.0.2.10",
		VisibleData:    "Jag samtycker.",
		Format:         bankid.UserVisibleDataFormatSimpleMarkdownV1,
		NonVisibleData: []byte(`{"order":"1"}`),
		ProducedAt:     producedAt,
		Risk:           string(bankid.RiskModerate),
	}

	pki := bankidTesting.NewPki(t)
	server, exchanges := bankidTesting.NewApi(t, pki, func(*bankidTesting.Exchange) (int, string) {
		return http.StatusOK, bankidTesting.CompleteCollect(t, orderRef, completion)
	})
	client, err := bankid.New(server.URL+"/rp/v6.0", pki.ClientCertificate, pki.RootPem)
	if err != nil {
		t.Fatalf("bankid new: %v", err)
	}

	response, err := client.Collect(context.Background(), orderRef)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	data := response.CompletionData
	if response.Status != bankid.StatusComplete || data == nil || data.User == nil || data.Device == nil {
		t.Fatalf("collect = %+v, want a completion", response)
	}
	if data.User.PersonalNumber != completion.PersonalNumber || data.User.Name != "Testa Testsson" ||
		data.Device.IpAddress != completion.IpAddress || data.Risk != bankid.RiskModerate {
		t.Errorf("completion = %+v, %+v", data.User, data.Device)
	}

	signed, err := bankid.ReadSignedData(data.Signature)
	if err != nil {
		t.Fatalf("read signed data: %v", err)
	}
	if signed.UserVisibleData != completion.VisibleData || signed.UserVisibleDataFormat != completion.Format ||
		!bytes.Equal(signed.UserNonVisibleData, completion.NonVisibleData) {
		t.Errorf("signed data = %+v", signed)
	}

	got, err := bankid.OcspProducedAt(data.OcspResponse)
	if err != nil || !got.Equal(producedAt) {
		t.Errorf("ocsp produced at = %v, %v, want %v", got, err, producedAt)
	}

	seen := exchanges()
	if len(seen) != 1 || seen[0].Path != "/rp/v6.0/collect" || seen[0].ClientCommonName != "Acme RP" || seen[0].ProtoMajor != 1 {
		t.Errorf("exchanges = %+v", seen)
	}
}
