package bankid

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

func TestQrData(t *testing.T) {
	t.Parallel()

	// BankID's own example, from https://developers.bankid.com/how-to-guides/qr-code.
	const (
		token  = "67df3917-fa0d-44e5-b327-edcc928297f8" //nolint:gosec // BankID's published example, not a credential
		secret = "d28db9a7-4cde-429e-a983-359be676944c" //nolint:gosec // BankID's published example, not a credential
	)

	testCases := []struct {
		name    string
		elapsed time.Duration
		want    string
	}{
		{name: "at the start", elapsed: 0, want: "bankid." + token + ".0.dc69358e712458a66a7525beef148ae8526b1c71610eff2c16cdffb4cdac9bf8"},
		{name: "one second in", elapsed: time.Second, want: "bankid." + token + ".1.949d559bf23403952a94d103e67743126381eda00f0b3cbddbf7c96b1adcbce2"},
		{name: "two seconds in", elapsed: 2 * time.Second, want: "bankid." + token + ".2.a9e5ec59cb4eee4ef4117150abc58fad7a85439a6a96ccbecc3668b41795b3f3"},
		{name: "a part second counts as none", elapsed: 1999 * time.Millisecond, want: "bankid." + token + ".1.949d559bf23403952a94d103e67743126381eda00f0b3cbddbf7c96b1adcbce2"},
		{name: "a clock gone back counts from zero", elapsed: -3 * time.Second, want: "bankid." + token + ".0.dc69358e712458a66a7525beef148ae8526b1c71610eff2c16cdffb4cdac9bf8"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := QrData(token, secret, testCase.elapsed); got != testCase.want {
				t.Errorf("QrData() = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestOrderRequestWire(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                string
		request             *OrderRequest
		visibleDataRequired bool
		wantErr             bool
		want                *orderRequest
	}{
		{
			name:    "the least an identification takes",
			request: &OrderRequest{EndUserIp: "192.0.2.10"},
			want:    &orderRequest{EndUserIp: "192.0.2.10"},
		},
		{
			name: "the texts are encoded",
			request: &OrderRequest{
				EndUserIp:             "2001:db8::1",
				UserVisibleData:       "Jag samtycker",
				UserVisibleDataFormat: UserVisibleDataFormatSimpleMarkdownV1,
				UserNonVisibleData:    []byte{0, 1, 2, 0xff},
			},
			visibleDataRequired: true,
			want: &orderRequest{
				EndUserIp:             "2001:db8::1",
				UserVisibleData:       base64.StdEncoding.EncodeToString([]byte("Jag samtycker")),
				UserVisibleDataFormat: UserVisibleDataFormatSimpleMarkdownV1,
				UserNonVisibleData:    "AAEC/w==",
			},
		},
		{
			name: "web and a step up pass through",
			request: &OrderRequest{
				EndUserIp:   "192.0.2.10",
				Web:         &Web{ReferringDomain: "acme.example", UserAgent: "Mozilla/5.0"},
				Requirement: &Requirement{StepUp: []string{StepUpMrtd, StepUpFace}, PersonalNumber: "199001019802"},
				ReturnRisk:  true,
			},
			want: &orderRequest{
				EndUserIp:   "192.0.2.10",
				Web:         &Web{ReferringDomain: "acme.example", UserAgent: "Mozilla/5.0"},
				Requirement: &Requirement{StepUp: []string{StepUpMrtd, StepUpFace}, PersonalNumber: "199001019802"},
				ReturnRisk:  true,
			},
		},
		{name: "no request", request: nil, wantErr: true},
		{name: "no address", request: &OrderRequest{}, wantErr: true},
		{name: "an address that is not one", request: &OrderRequest{EndUserIp: "192.0.2.10:443"}, wantErr: true},
		{name: "a signature of nothing", request: &OrderRequest{EndUserIp: "192.0.2.10"}, visibleDataRequired: true, wantErr: true},
		{name: "an unknown format", request: &OrderRequest{EndUserIp: "192.0.2.10", UserVisibleData: "x", UserVisibleDataFormat: "markdown"}, wantErr: true},
		{name: "a format of nothing", request: &OrderRequest{EndUserIp: "192.0.2.10", UserVisibleDataFormat: UserVisibleDataFormatPlaintext}, wantErr: true},
		{name: "both web and app", request: &OrderRequest{EndUserIp: "192.0.2.10", Web: &Web{UserAgent: "x"}, App: &App{DeviceOs: "x"}}, wantErr: true},
		{name: "an empty web", request: &OrderRequest{EndUserIp: "192.0.2.10", Web: &Web{}}, wantErr: true},
		{name: "an empty app", request: &OrderRequest{EndUserIp: "192.0.2.10", App: &App{}}, wantErr: true},
		{name: "a domain in upper case", request: &OrderRequest{EndUserIp: "192.0.2.10", Web: &Web{ReferringDomain: "Acme.example"}}, wantErr: true},
		{name: "both mrtd and a step up", request: &OrderRequest{EndUserIp: "192.0.2.10", Requirement: &Requirement{Mrtd: true, StepUp: []string{StepUpMrtd}}}, wantErr: true},
		{name: "face alone", request: &OrderRequest{EndUserIp: "192.0.2.10", Requirement: &Requirement{StepUp: []string{StepUpFace}}}, wantErr: true},
		{name: "an unknown step up", request: &OrderRequest{EndUserIp: "192.0.2.10", Requirement: &Requirement{StepUp: []string{StepUpMrtd, "retina"}}}, wantErr: true},
		{name: "a short personal number", request: &OrderRequest{EndUserIp: "192.0.2.10", Requirement: &Requirement{PersonalNumber: "9001019802"}}, wantErr: true},
		{name: "a personal number with a dash", request: &OrderRequest{EndUserIp: "192.0.2.10", Requirement: &Requirement{PersonalNumber: "20000101-238"}}, wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := testCase.request.wire(testCase.visibleDataRequired)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("wire() = %+v, want an error", got)
				}
				if testCase.request != nil && !errors.Is(err, altshiftErrors.ErrValidationError) {
					t.Errorf("wire() error = %v, want a validation error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("wire() error = %v", err)
			}
			gotData, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("json marshal (got): %v", err)
			}
			wantData, err := json.Marshal(testCase.want)
			if err != nil {
				t.Fatalf("json marshal (want): %v", err)
			}
			if string(gotData) != string(wantData) {
				t.Errorf("wire() = %s, want %s", gotData, wantData)
			}
		})
	}
}

// testPki is a root, a server certificate it issues for the loopback address, and a relying party's
// certificate from another root, as BankID's are.
type testPki struct {
	rootPem           []byte
	serverCertificate tls.Certificate
	clientCertificate tls.Certificate
	clientRoots       *x509.CertPool
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	return key
}

func issue(t *testing.T, template *x509.Certificate, key *ecdsa.PrivateKey, issuer *x509.Certificate, issuerKey *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	template.SerialNumber = big.NewInt(time.Now().UnixNano())
	template.NotBefore = time.Now().Add(-time.Hour)
	template.NotAfter = time.Now().Add(time.Hour)
	if issuer == nil {
		issuer, issuerKey = template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, issuer, &key.PublicKey, issuerKey)
	if err != nil {
		t.Fatalf("x509 create certificate: %v", err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("x509 parse certificate: %v", err)
	}
	return certificate
}

func newRoot(t *testing.T, name string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key := newKey(t)
	root := issue(t, &x509.Certificate{
		Subject:               pkix.Name{CommonName: name},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}, key, nil, nil)
	return root, key
}

func newTestPki(t *testing.T) *testPki {
	t.Helper()

	serverRoot, serverRootKey := newRoot(t, "Test SSL Root")
	serverKey := newKey(t)
	server := issue(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "appapi2.test.example"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, serverKey, serverRoot, serverRootKey)

	clientRoot, clientRootKey := newRoot(t, "Test RP CA")
	clientKey := newKey(t)
	client := issue(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "Acme RP", Organization: []string{"Acme AB"}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, clientKey, clientRoot, clientRootKey)

	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(clientRoot)

	return &testPki{
		rootPem:           pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverRoot.Raw}),
		serverCertificate: tls.Certificate{Certificate: [][]byte{server.Raw}, PrivateKey: serverKey},
		clientCertificate: tls.Certificate{Certificate: [][]byte{client.Raw}, PrivateKey: clientKey},
		clientRoots:       clientRoots,
	}
}

// exchange is what the fake API saw of a request.
type exchange struct {
	path         string
	contentType  string
	protoMajor   int
	clientCommon string
	body         []byte
}

// newFakeApi starts a server that takes only clients the relying party's root issued, offers HTTP/2
// beside HTTP/1.1, and answers each request with respond. The function it returns gives the
// exchanges so far.
func newFakeApi(t *testing.T, pki *testPki, respond func(*exchange) (int, string)) (*httptest.Server, func() []*exchange) {
	t.Helper()

	var mutex sync.Mutex
	var exchanges []*exchange
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("io read all (request body): %v", err)
		}
		seen := &exchange{
			path:        request.URL.Path,
			contentType: request.Header.Get("Content-Type"),
			protoMajor:  request.ProtoMajor,
			body:        body,
		}
		if request.TLS != nil && len(request.TLS.PeerCertificates) != 0 {
			seen.clientCommon = request.TLS.PeerCertificates[0].Subject.CommonName
		}
		mutex.Lock()
		exchanges = append(exchanges, seen)
		mutex.Unlock()

		status, responseBody := respond(seen)
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		_, _ = io.WriteString(writer, responseBody)
	}))
	server.EnableHTTP2 = true
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{pki.serverCertificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.clientRoots,
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	return server, func() []*exchange {
		mutex.Lock()
		defer mutex.Unlock()
		return slices.Clone(exchanges)
	}
}

func newTestClient(t *testing.T, pki *testPki, server *httptest.Server, now time.Time) *Client {
	t.Helper()
	client, err := New(server.URL+"/rp/v6.0", &pki.clientCertificate, pki.rootPem)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	client.Now = func() time.Time { return now }
	return client
}

const startedOrder = `{"orderRef":"131daac9-16c6-4618-beb0-365768f37288","autoStartToken":"7c40b5c9-fa74-49cf-b98c-bfe651f9a7c6","qrStartToken":"67df3917-fa0d-44e5-b327-edcc928297f8","qrStartSecret":"d28db9a7-4cde-429e-a983-359be676944c"}`

func TestStart(t *testing.T) {
	t.Parallel()

	pki := newTestPki(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	testCases := []struct {
		name         string
		sign         bool
		request      *OrderRequest
		responses    []string
		statuses     []int
		wantPath     string
		wantAttempts int
		wantErr      bool
		wantCode     string
		wantStatus   int
		wantBody     string
	}{
		{
			name:         "a signature",
			sign:         true,
			request:      &OrderRequest{EndUserIp: "192.0.2.10", UserVisibleData: "Samtycke", UserNonVisibleData: []byte{1, 2, 3}},
			responses:    []string{startedOrder},
			statuses:     []int{http.StatusOK},
			wantPath:     "/rp/v6.0/sign",
			wantAttempts: 1,
			wantBody:     `{"endUserIp":"192.0.2.10","userVisibleData":"U2FtdHlja2U=","userNonVisibleData":"AQID"}`,
		},
		{
			name:         "an identification",
			request:      &OrderRequest{EndUserIp: "192.0.2.10", ReturnRisk: true},
			responses:    []string{startedOrder},
			statuses:     []int{http.StatusOK},
			wantPath:     "/rp/v6.0/auth",
			wantAttempts: 1,
			wantBody:     `{"endUserIp":"192.0.2.10","returnRisk":true}`,
		},
		{
			name:         "a refusal is an error with its code",
			request:      &OrderRequest{EndUserIp: "192.0.2.10"},
			responses:    []string{`{"errorCode":"alreadyInProgress","details":"Order already in progress for pno"}`},
			statuses:     []int{http.StatusBadRequest},
			wantAttempts: 1,
			wantErr:      true,
			wantCode:     ErrorCodeAlreadyInProgress,
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:         "maintenance is retried",
			request:      &OrderRequest{EndUserIp: "192.0.2.10"},
			responses:    []string{`{"errorCode":"maintenance","details":""}`, startedOrder},
			statuses:     []int{http.StatusServiceUnavailable, http.StatusOK},
			wantPath:     "/rp/v6.0/auth",
			wantAttempts: 2,
		},
		{
			name:         "an internal error is not retried",
			request:      &OrderRequest{EndUserIp: "192.0.2.10"},
			responses:    []string{`{"errorCode":"internalError","details":""}`},
			statuses:     []int{http.StatusInternalServerError},
			wantAttempts: 1,
			wantErr:      true,
			wantCode:     ErrorCodeInternalError,
			wantStatus:   http.StatusInternalServerError,
		},
		{
			name:         "a refusal without a body keeps its status",
			request:      &OrderRequest{EndUserIp: "192.0.2.10"},
			responses:    []string{""},
			statuses:     []int{http.StatusMethodNotAllowed},
			wantAttempts: 1,
			wantErr:      true,
			wantStatus:   http.StatusMethodNotAllowed,
		},
		{
			name:         "an order without its secret",
			request:      &OrderRequest{EndUserIp: "192.0.2.10"},
			responses:    []string{`{"orderRef":"a","autoStartToken":"b","qrStartToken":"c"}`},
			statuses:     []int{http.StatusOK},
			wantAttempts: 1,
			wantErr:      true,
		},
		{
			name:         "an invalid request is not sent",
			sign:         true,
			request:      &OrderRequest{EndUserIp: "192.0.2.10"},
			wantAttempts: 0,
			wantErr:      true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var attempt atomic.Int32
			server, exchanges := newFakeApi(t, pki, func(*exchange) (int, string) {
				i := int(attempt.Add(1)) - 1
				return testCase.statuses[i], testCase.responses[i]
			})
			client := newTestClient(t, pki, server, now)

			start := client.Auth
			if testCase.sign {
				start = client.Sign
			}
			order, err := start(context.Background(), testCase.request)

			seenExchanges := exchanges()
			if got := len(seenExchanges); got != testCase.wantAttempts {
				t.Errorf("attempts = %d, want %d", got, testCase.wantAttempts)
			}
			for _, seen := range seenExchanges {
				if seen.contentType != "application/json" {
					t.Errorf("content type = %q, want exactly application/json", seen.contentType)
				}
				if seen.protoMajor != 1 {
					t.Errorf("protocol = HTTP/%d, want HTTP/1.1", seen.protoMajor)
				}
				if seen.clientCommon != "Acme RP" {
					t.Errorf("client certificate = %q, want the relying party's", seen.clientCommon)
				}
			}

			if testCase.wantErr {
				if err == nil {
					t.Fatalf("start() = %+v, want an error", order)
				}
				if testCase.wantStatus != 0 {
					refusal, ok := errors.AsType[*Error](err)
					if !ok {
						t.Fatalf("start() error = %v, want an *Error", err)
					}
					if refusal.StatusCode != testCase.wantStatus || refusal.ErrorCode != testCase.wantCode {
						t.Errorf("refusal = %d %q, want %d %q", refusal.StatusCode, refusal.ErrorCode, testCase.wantStatus, testCase.wantCode)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("start() error = %v", err)
			}

			last := seenExchanges[len(seenExchanges)-1]
			if last.path != testCase.wantPath {
				t.Errorf("path = %q, want %q", last.path, testCase.wantPath)
			}
			if testCase.wantBody != "" && string(last.body) != testCase.wantBody {
				t.Errorf("body = %s, want %s", last.body, testCase.wantBody)
			}
			if order.OrderRef != "131daac9-16c6-4618-beb0-365768f37288" || order.QrStartSecret != "d28db9a7-4cde-429e-a983-359be676944c" {
				t.Errorf("order = %+v", order)
			}
			if !order.StartedAt.Equal(now) {
				t.Errorf("started at = %v, want %v", order.StartedAt, now)
			}
		})
	}
}

const completeOrder = `{
  "orderRef": "131daac9-16c6-4618-beb0-365768f37288",
  "status": "complete",
  "completionData": {
    "user": {"personalNumber": "199001019802", "name": "Alex Johnson", "givenName": "Alex", "surname": "Johnson"},
    "device": {"ipAddress": "192.0.2.10", "uhi": "OZvYM9VvyiAmG7NA5jU5zqGcVpo="},
    "bankIdIssueDate": "2023-04-01Z",
    "stepUp": {"mrtd": true},
    "signature": "PHNpZ25hdHVyZS8+",
    "ocspResponse": "MAo=",
    "risk": "low",
    "aMemberAddedLater": {"x": 1}
  }
}`

func TestCollect(t *testing.T) {
	t.Parallel()

	pki := newTestPki(t)
	const orderRef = "131daac9-16c6-4618-beb0-365768f37288"

	testCases := []struct {
		name         string
		status       int
		response     string
		wantErr      bool
		wantBad      bool
		wantStatus   Status
		wantHintCode HintCode
		check        func(*testing.T, *CollectResponse)
	}{
		{
			name:         "pending",
			status:       http.StatusOK,
			response:     `{"orderRef":"` + orderRef + `","status":"pending","hintCode":"outstandingTransaction"}`,
			wantStatus:   StatusPending,
			wantHintCode: HintCodeOutstandingTransaction,
		},
		{
			name:         "failed",
			status:       http.StatusOK,
			response:     `{"orderRef":"` + orderRef + `","status":"failed","hintCode":"userCancel"}`,
			wantStatus:   StatusFailed,
			wantHintCode: HintCodeUserCancel,
		},
		{
			name:         "a hint code added later is kept",
			status:       http.StatusOK,
			response:     `{"orderRef":"` + orderRef + `","status":"pending","hintCode":"userRetina"}`,
			wantStatus:   StatusPending,
			wantHintCode: "userRetina",
		},
		{
			name:       "complete, with a member added later",
			status:     http.StatusOK,
			response:   completeOrder,
			wantStatus: StatusComplete,
			check: func(t *testing.T, collected *CollectResponse) {
				completion := collected.CompletionData
				if completion.User.PersonalNumber != "199001019802" || completion.User.GivenName != "Alex" {
					t.Errorf("user = %+v", completion.User)
				}
				if completion.Device.IpAddress != "192.0.2.10" || !completion.StepUp.Mrtd || completion.Risk != RiskLow {
					t.Errorf("completion data = %+v", completion)
				}
				if completion.Signature != "PHNpZ25hdHVyZS8+" {
					t.Errorf("signature = %q, want it as the api encoded it", completion.Signature)
				}
				if string(collected.Raw) != completeOrder {
					t.Errorf("raw = %s, want the answer as sent", collected.Raw)
				}
			},
		},
		{
			name:     "complete without a signature",
			status:   http.StatusOK,
			response: `{"orderRef":"` + orderRef + `","status":"complete","completionData":{"user":{"personalNumber":"199001019802"},"ocspResponse":"MAo="}}`,
			wantErr:  true,
			wantBad:  true,
		},
		{
			name:     "complete without completion data",
			status:   http.StatusOK,
			response: `{"orderRef":"` + orderRef + `","status":"complete"}`,
			wantErr:  true,
			wantBad:  true,
		},
		{
			name:     "an unknown status",
			status:   http.StatusOK,
			response: `{"orderRef":"` + orderRef + `","status":"paused"}`,
			wantErr:  true,
			wantBad:  true,
		},
		{
			name:     "another order",
			status:   http.StatusOK,
			response: `{"orderRef":"another","status":"pending","hintCode":"noClient"}`,
			wantErr:  true,
			wantBad:  true,
		},
		{
			name:     "an order no longer there",
			status:   http.StatusBadRequest,
			response: `{"errorCode":"invalidParameters","details":"No such order"}`,
			wantErr:  true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, exchanges := newFakeApi(t, pki, func(*exchange) (int, string) { return testCase.status, testCase.response })
			client := newTestClient(t, pki, server, time.Now())

			collected, err := client.Collect(context.Background(), orderRef)

			if seen := exchanges(); len(seen) != 1 || seen[0].path != "/rp/v6.0/collect" || string(seen[0].body) != `{"orderRef":"`+orderRef+`"}` {
				t.Errorf("exchanges = %+v", seen)
			}
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("Collect() = %+v, want an error", collected)
				}
				if testCase.wantBad != errors.Is(err, ErrBadResponse) {
					t.Errorf("Collect() error = %v, bad response %t", err, testCase.wantBad)
				}
				return
			}
			if err != nil {
				t.Fatalf("Collect() error = %v", err)
			}
			if collected.Status != testCase.wantStatus || collected.HintCode != testCase.wantHintCode {
				t.Errorf("collected = %q %q, want %q %q", collected.Status, collected.HintCode, testCase.wantStatus, testCase.wantHintCode)
			}
			if testCase.check != nil {
				testCase.check(t, collected)
			}
		})
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()

	pki := newTestPki(t)

	testCases := []struct {
		name     string
		orderRef string
		status   int
		wantErr  bool
	}{
		{name: "cancelled", orderRef: "131daac9-16c6-4618-beb0-365768f37288", status: http.StatusOK},
		{name: "refused", orderRef: "131daac9-16c6-4618-beb0-365768f37288", status: http.StatusBadRequest, wantErr: true},
		{name: "no order", orderRef: "", wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, exchanges := newFakeApi(t, pki, func(*exchange) (int, string) { return testCase.status, "{}" })
			client := newTestClient(t, pki, server, time.Now())

			err := client.Cancel(context.Background(), testCase.orderRef)
			if (err != nil) != testCase.wantErr {
				t.Fatalf("Cancel() error = %v, want error %t", err, testCase.wantErr)
			}
			if seen := exchanges(); testCase.orderRef != "" && (len(seen) != 1 || seen[0].path != "/rp/v6.0/cancel") {
				t.Errorf("exchanges = %+v", seen)
			}
		})
	}
}

func TestServerTrust(t *testing.T) {
	t.Parallel()

	pki := newTestPki(t)
	otherRoot, _ := newRoot(t, "Another Root")
	otherRootPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: otherRoot.Raw})

	testCases := []struct {
		name    string
		rootPem []byte
		wantErr bool
	}{
		{name: "the server's root", rootPem: pki.rootPem},
		{name: "another root", rootPem: otherRootPem, wantErr: true},
		{name: "the production root", rootPem: ProductionRootPem, wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, exchanges := newFakeApi(t, pki, func(*exchange) (int, string) { return http.StatusOK, startedOrder })
			client, err := New(server.URL, &pki.clientCertificate, testCase.rootPem)
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			_, err = client.Auth(context.Background(), &OrderRequest{EndUserIp: "192.0.2.10"})
			if (err != nil) != testCase.wantErr {
				t.Errorf("Auth() error = %v, want error %t", err, testCase.wantErr)
			}
			// A client that does not trust the server sends it nothing.
			wantAnswered := 1
			if testCase.wantErr {
				wantAnswered = 0
			}
			if got := len(exchanges()); got != wantAnswered {
				t.Errorf("the server answered %d requests, want %d", got, wantAnswered)
			}
		})
	}
}

func TestNewHttpClient(t *testing.T) {
	t.Parallel()

	pki := newTestPki(t)

	testCases := []struct {
		name        string
		certificate *tls.Certificate
		rootPem     []byte
		wantErr     bool
	}{
		{name: "production", certificate: &pki.clientCertificate, rootPem: ProductionRootPem},
		{name: "test", certificate: &pki.clientCertificate, rootPem: TestRootPem},
		{name: "no certificate", certificate: nil, rootPem: TestRootPem, wantErr: true},
		{name: "an empty certificate", certificate: &tls.Certificate{}, rootPem: TestRootPem, wantErr: true},
		{name: "no root", certificate: &pki.clientCertificate, rootPem: []byte("not pem"), wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			client, err := NewHttpClient(testCase.certificate, testCase.rootPem)
			if (err != nil) != testCase.wantErr {
				t.Fatalf("NewHttpClient() error = %v, want error %t", err, testCase.wantErr)
			}
			if err != nil {
				return
			}
			transport, ok := client.Transport.(*http.Transport)
			if !ok {
				t.Fatalf("transport is a %T", client.Transport)
			}
			if transport.Protocols == nil || transport.Protocols.HTTP2() || !transport.Protocols.HTTP1() {
				t.Errorf("protocols = %v, want HTTP/1.1 alone", transport.Protocols)
			}
		})
	}
}

// TestTestEnvironment starts a signature in BankID's own test environment, collects it, and cancels
// it. It runs where BANKID_TEST_CERTIFICATE names a PEM file holding the test certificate BankID
// publishes and its key, unencrypted; see https://developers.bankid.com/test-portal/test-information.
// No test BankID is needed: the order is never picked up.
func TestTestEnvironment(t *testing.T) {
	t.Parallel()

	path := os.Getenv("BANKID_TEST_CERTIFICATE")
	if path == "" {
		t.Skip("BANKID_TEST_CERTIFICATE is not set")
	}
	pemData, err := os.ReadFile(path) //nolint:gosec // the developer names their own copy of the test certificate
	if err != nil {
		t.Fatalf("os read file: %v", err)
	}
	certificate, err := tls.X509KeyPair(pemData, pemData)
	if err != nil {
		t.Fatalf("tls x509 key pair: %v", err)
	}
	client, err := New(TestUrl, &certificate, TestRootPem)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	order, err := client.Sign(ctx, &OrderRequest{
		EndUserIp:             "192.0.2.10",
		UserVisibleData:       "# Test\nA signature from utils_go's tests, never to be picked up.",
		UserVisibleDataFormat: UserVisibleDataFormatSimpleMarkdownV1,
		UserNonVisibleData:    []byte("a digest would go here"),
		ReturnRisk:            true,
		Web:                   &Web{ReferringDomain: "acme.example", UserAgent: "utils_go bankid test"},
	})
	if err != nil {
		t.Fatalf("Sign() error = %v", err)
	}

	pattern := regexp.MustCompile(`^bankid\.` + regexp.QuoteMeta(order.QrStartToken) + `\.0\.[0-9a-f]{64}$`)
	if data := QrData(order.QrStartToken, order.QrStartSecret, 0); !pattern.MatchString(data) {
		t.Errorf("QrData() = %q", data)
	}

	collected, err := client.Collect(ctx, order.OrderRef)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if collected.Status != StatusPending || collected.HintCode != HintCodeOutstandingTransaction {
		t.Errorf("collected = %q %q, want pending outstandingTransaction", collected.Status, collected.HintCode)
	}

	if err := client.Cancel(ctx, order.OrderRef); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}

	_, err = client.Collect(ctx, order.OrderRef)
	refusal, ok := errors.AsType[*Error](err)
	if !ok || refusal.ErrorCode != ErrorCodeInvalidParameters {
		t.Errorf("Collect() after Cancel() error = %v, want invalidParameters", err)
	}
	if ok && !strings.Contains(refusal.Error(), "invalidParameters") {
		t.Errorf("refusal = %q", refusal.Error())
	}
}
