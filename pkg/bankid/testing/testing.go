// Package testing stands in for BankID's relying party API in tests: a TLS server that asks for the
// relying party's certificate as BankID's does, the certificates for both sides, and completions whose
// signature and OCSP response carry what a test gives them.
//
// What it builds is shaped as BankID's is, not signed as BankID's is: the signature's SignatureValue
// and the OCSP response's signature are placeholders. They are for code that reads a completion, not
// for code that verifies one.
//
// It does not import package bankid, so that package's own tests can use it.
package testing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"encoding/xml"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// Pki is a root, a server certificate it issues for the loopback address, and a relying party's
// certificate from another root, as BankID's are.
type Pki struct {
	// RootPem is the server's root, for the client to trust.
	RootPem           []byte
	ServerCertificate *tls.Certificate
	// ClientCertificate is the relying party's, for the client to present.
	ClientCertificate *tls.Certificate
	// ClientRoots is what the server takes a client certificate from.
	ClientRoots *x509.CertPool
}

// NewKey returns a new P-256 key.
func NewKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	return key
}

// Issue issues template's certificate for key, valid for the hour either side of now, by issuer and
// issuerKey, or self-signed where issuer is nil.
func Issue(t testing.TB, template *x509.Certificate, key *ecdsa.PrivateKey, issuer *x509.Certificate, issuerKey *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		t.Fatalf("rand int: %v", err)
	}
	template.SerialNumber = serialNumber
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

// NewRoot returns a new self-signed CA of the name, and its key.
func NewRoot(t testing.TB, name string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key := NewKey(t)
	root := Issue(t, &x509.Certificate{
		Subject:               pkix.Name{CommonName: name},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}, key, nil, nil)
	return root, key
}

// NewPki returns the certificates of a fake API and a relying party that reaches it.
func NewPki(t testing.TB) *Pki {
	t.Helper()

	serverRoot, serverRootKey := NewRoot(t, "Test SSL Root")
	serverKey := NewKey(t)
	server := Issue(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "appapi2.test.example"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, serverKey, serverRoot, serverRootKey)

	clientRoot, clientRootKey := NewRoot(t, "Test RP CA")
	clientKey := NewKey(t)
	client := Issue(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "Acme RP", Organization: []string{"Acme AB"}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, clientKey, clientRoot, clientRootKey)

	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(clientRoot)

	return &Pki{
		RootPem:           pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverRoot.Raw}),
		ServerCertificate: &tls.Certificate{Certificate: [][]byte{server.Raw}, PrivateKey: serverKey},
		ClientCertificate: &tls.Certificate{Certificate: [][]byte{client.Raw}, PrivateKey: clientKey},
		ClientRoots:       clientRoots,
	}
}

// Exchange is what the fake API saw of a request.
type Exchange struct {
	Path        string
	ContentType string
	ProtoMajor  int
	// ClientCommonName is the common name of the certificate the client presented.
	ClientCommonName string
	Body             []byte
}

// NewApi starts a server that takes only clients pki's relying party root issued, offers HTTP/2
// beside HTTP/1.1 as a server may, and answers each request with respond's status and JSON body. The
// function it returns gives the exchanges so far. The server is closed when the test ends.
func NewApi(t testing.TB, pki *Pki, respond func(*Exchange) (int, string)) (*httptest.Server, func() []*Exchange) {
	t.Helper()

	var mutex sync.Mutex
	var exchanges []*Exchange
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("io read all (request body): %v", err)
		}
		seen := &Exchange{
			Path:        request.URL.Path,
			ContentType: request.Header.Get("Content-Type"),
			ProtoMajor:  request.ProtoMajor,
			Body:        body,
		}
		if request.TLS != nil && len(request.TLS.PeerCertificates) != 0 {
			seen.ClientCommonName = request.TLS.PeerCertificates[0].Subject.CommonName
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
		Certificates: []tls.Certificate{*pki.ServerCertificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.ClientRoots,
		MinVersion:   tls.VersionTLS12,
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	return server, func() []*Exchange {
		mutex.Lock()
		defer mutex.Unlock()
		return slices.Clone(exchanges)
	}
}

type xmlSignature struct {
	XMLName        xml.Name `xml:"http://www.w3.org/2000/09/xmldsig# Signature"`
	SignedInfo     string   `xml:"SignedInfo"`
	SignatureValue string   `xml:"SignatureValue"`
	Object         xmlObject
}

type xmlObject struct {
	XMLName    xml.Name `xml:"Object"`
	SignedData xmlSignedData
}

type xmlSignedData struct {
	XMLName           xml.Name        `xml:"http://www.bankid.com/signature/v1.0.0/types bankIdSignedData"`
	Id                string          `xml:"Id,attr"`
	UsrVisibleData    *xmlVisibleData `xml:"usrVisibleData,omitempty"`
	UsrNonVisibleData string          `xml:"usrNonVisibleData,omitempty"`
	SrvInfo           xmlSrvInfo      `xml:"srvInfo"`
}

type xmlVisibleData struct {
	Charset string `xml:"charset,attr"`
	Visible string `xml:"visible,attr"`
	Format  string `xml:"format,attr,omitempty"`
	Value   string `xml:",chardata"`
}

type xmlSrvInfo struct {
	Name  string `xml:"name"`
	Nonce string `xml:"nonce"`
}

// Signature returns a base64-encoded XML signature laid out as BankID's signature profile lays one
// out, whose bankIdSignedData carries the visible data, in format where it is not empty, and the
// non-visible data where it is not nil.
func Signature(t testing.TB, visibleData string, format string, nonVisibleData []byte) string {
	t.Helper()

	signedData := xmlSignedData{
		Id: "bidSignedData",
		SrvInfo: xmlSrvInfo{
			Name:  base64.StdEncoding.EncodeToString([]byte("name=Acme AB,serialNumber=0000000000")),
			Nonce: base64.StdEncoding.EncodeToString([]byte("nonce")),
		},
	}
	if visibleData != "" {
		signedData.UsrVisibleData = &xmlVisibleData{
			Charset: "UTF-8",
			Visible: "wysiwys",
			Format:  format,
			Value:   base64.StdEncoding.EncodeToString([]byte(visibleData)),
		}
	}
	if nonVisibleData != nil {
		signedData.UsrNonVisibleData = base64.StdEncoding.EncodeToString(nonVisibleData)
	}

	document, err := xml.Marshal(&xmlSignature{
		SignatureValue: base64.StdEncoding.EncodeToString([]byte("not a signature")),
		Object:         xmlObject{SignedData: signedData},
	})
	if err != nil {
		t.Fatalf("xml marshal (signature): %v", err)
	}
	return base64.StdEncoding.EncodeToString(append([]byte(xml.Header), document...))
}

type ocspResponse struct {
	Status   asn1.Enumerated
	Response ocspResponseBytes `asn1:"explicit,tag:0"`
}

type ocspResponseBytes struct {
	Type     asn1.ObjectIdentifier
	Response []byte
}

type basicOcspResponse struct {
	ResponseData       ocspResponseData
	SignatureAlgorithm pkix.AlgorithmIdentifier
	Signature          asn1.BitString
}

type ocspResponseData struct {
	ResponderId asn1.RawValue
	ProducedAt  time.Time `asn1:"generalized"`
	Responses   []asn1.RawValue
}

// OcspResponse returns a base64-encoded DER OCSP response, successful and basic, produced at
// producedAt by a responder named by key hash, with one response whose content is a placeholder.
func OcspResponse(t testing.TB, producedAt time.Time) string {
	t.Helper()

	keyHash, err := asn1.Marshal(make([]byte, 20))
	if err != nil {
		t.Fatalf("asn1 marshal (key hash): %v", err)
	}
	single, err := asn1.Marshal(struct{ Placeholder int }{Placeholder: 0})
	if err != nil {
		t.Fatalf("asn1 marshal (single response): %v", err)
	}
	basic, err := asn1.Marshal(basicOcspResponse{
		ResponseData: ocspResponseData{
			// byKey [2] KeyHash, RFC 6960 4.2.1.
			ResponderId: asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 2, IsCompound: true, Bytes: keyHash},
			ProducedAt:  producedAt.UTC(),
			Responses:   []asn1.RawValue{{FullBytes: single}},
		},
		// sha256WithRSAEncryption.
		SignatureAlgorithm: pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 11}},
		Signature:          asn1.BitString{Bytes: []byte("not a signature"), BitLength: 8 * len("not a signature")},
	})
	if err != nil {
		t.Fatalf("asn1 marshal (basic ocsp response): %v", err)
	}
	der, err := asn1.Marshal(ocspResponse{
		Response: ocspResponseBytes{Type: asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 48, 1, 1}, Response: basic},
	})
	if err != nil {
		t.Fatalf("asn1 marshal (ocsp response): %v", err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

// Completion is what a test wants a completed order to say.
type Completion struct {
	PersonalNumber string
	GivenName      string
	Surname        string
	// IpAddress is the address BankID saw the user's device at.
	IpAddress string
	// VisibleData, Format and NonVisibleData are what the signature says was signed.
	VisibleData    string
	Format         string
	NonVisibleData []byte
	// ProducedAt is when the OCSP response was produced.
	ProducedAt time.Time
	// Risk is BankID's assessment; empty for none.
	Risk string
}

// CompleteCollect returns the body of a collect response for a completed order of orderRef, saying
// what completion says.
func CompleteCollect(t testing.TB, orderRef string, completion *Completion) string {
	t.Helper()
	if completion == nil {
		completion = &Completion{}
	}

	type user struct {
		PersonalNumber string `json:"personalNumber"`
		Name           string `json:"name"`
		GivenName      string `json:"givenName"`
		Surname        string `json:"surname"`
	}
	type device struct {
		IpAddress string `json:"ipAddress"`
		Uhi       string `json:"uhi"`
	}
	type completionData struct {
		User            *user   `json:"user"`
		Device          *device `json:"device"`
		BankIdIssueDate string  `json:"bankIdIssueDate"`
		Signature       string  `json:"signature"`
		OcspResponse    string  `json:"ocspResponse"`
		Risk            string  `json:"risk,omitzero"`
	}
	type collectResponse struct {
		OrderRef       string          `json:"orderRef"`
		Status         string          `json:"status"`
		CompletionData *completionData `json:"completionData"`
	}

	producedAt := completion.ProducedAt
	if producedAt.IsZero() {
		producedAt = time.Now()
	}
	body, err := json.Marshal(&collectResponse{
		OrderRef: orderRef,
		Status:   "complete",
		CompletionData: &completionData{
			User: &user{
				PersonalNumber: completion.PersonalNumber,
				Name:           completion.GivenName + " " + completion.Surname,
				GivenName:      completion.GivenName,
				Surname:        completion.Surname,
			},
			Device:          &device{IpAddress: completion.IpAddress, Uhi: "OZvYM9VvyiAmG7NA5jU5zRGcVq5PPHrwvf2AAWJIpGU="},
			BankIdIssueDate: "2020-02-01Z",
			Signature:       Signature(t, completion.VisibleData, completion.Format, completion.NonVisibleData),
			OcspResponse:    OcspResponse(t, producedAt),
			Risk:            completion.Risk,
		},
	})
	if err != nil {
		t.Fatalf("json marshal (collect response): %v", err)
	}
	return string(body)
}
