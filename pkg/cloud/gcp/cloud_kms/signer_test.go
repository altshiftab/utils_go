package cloud_kms

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_kms/types/asymmetric_sign_request"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_kms/types/asymmetric_sign_response"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_kms/types/public_key"
)

// fakeKms serves a key version's public half under the given algorithm and signs with signingKey, which a test may make another key than the one it publishes. Under a PSS algorithm it signs PSS with a salt as long as the digest, as KMS does.
func fakeKms(t *testing.T, algorithm string, publishedKey crypto.Signer, signingKey crypto.Signer) http.HandlerFunc {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(publishedKey.Public())
	if err != nil {
		t.Fatalf("x509 marshal pkix public key: %v", err)
	}
	publicPem := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/publicKey"):
			writeJson(t, w, &public_key.PublicKey{Pem: publicPem, Algorithm: algorithm})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":asymmetricSign"):
			var request asymmetric_sign_request.Request
			if err := json.UnmarshalRead(r.Body, &request); err != nil || request.Digest == nil {
				t.Errorf("decode request: %v", err)
				return
			}
			digest, err := base64.StdEncoding.DecodeString(request.Digest.Sha256)
			if err != nil {
				t.Errorf("decode digest: %v", err)
				return
			}
			var opts crypto.SignerOpts = crypto.SHA256
			if strings.HasPrefix(algorithm, "RSA_SIGN_PSS_") {
				opts = &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA256}
			}
			signature, err := signingKey.Sign(rand.Reader, digest, opts)
			if err != nil {
				t.Errorf("sign: %v", err)
				return
			}
			writeJson(t, w, &asymmetric_sign_response.Response{Signature: base64.StdEncoding.EncodeToString(signature)})
		default:
			http.NotFound(w, r)
		}
	}
}

func TestSigner(t *testing.T) {
	t.Parallel()

	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa generate key: %v", err)
	}
	digest := sha256.Sum256([]byte("the signed attributes"))

	testCases := []struct {
		name        string
		algorithm   string
		published   crypto.Signer
		signing     crypto.Signer
		opts        crypto.SignerOpts
		wantNewErr  error
		wantSignErr error
	}{
		{name: "ecdsa p-256", algorithm: "EC_SIGN_P256_SHA256", published: ecdsaKey, signing: ecdsaKey, opts: crypto.SHA256},
		{name: "rsa pkcs #1 v1.5", algorithm: "RSA_SIGN_PKCS1_2048_SHA256", published: rsaKey, signing: rsaKey, opts: crypto.SHA256},
		{name: "rsa pss, the salt as long as the hash", algorithm: "RSA_SIGN_PSS_2048_SHA256", published: rsaKey, signing: rsaKey, opts: &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA256}},
		{name: "rsa pss, the salt's length given", algorithm: "RSA_SIGN_PSS_2048_SHA256", published: rsaKey, signing: rsaKey, opts: &rsa.PSSOptions{SaltLength: 32, Hash: crypto.SHA256}},
		{name: "a key algorithm it cannot sign with", algorithm: "RSA_SIGN_PSS_2048_SHA512", published: rsaKey, signing: rsaKey, opts: crypto.SHA256, wantNewErr: ErrUnsupportedAlgorithm},
		{name: "an rsa key under an ecdsa algorithm", algorithm: "EC_SIGN_P256_SHA256", published: rsaKey, signing: rsaKey, opts: crypto.SHA256, wantNewErr: ErrUnsupportedAlgorithm},
		{name: "an ecdsa key under an rsa algorithm", algorithm: "RSA_SIGN_PSS_2048_SHA256", published: ecdsaKey, signing: ecdsaKey, opts: crypto.SHA256, wantNewErr: ErrUnsupportedAlgorithm},
		{name: "a signature from another key", algorithm: "EC_SIGN_P256_SHA256", published: ecdsaKey, signing: otherKey, opts: crypto.SHA256, wantSignErr: ErrSignatureInvalid},
		{name: "a pkcs #1 v1.5 signature from a pss key version", algorithm: "RSA_SIGN_PSS_2048_SHA256", published: rsaKey, signing: rsaKey, opts: crypto.SHA256, wantSignErr: ErrUnsupportedAlgorithm},
		{name: "a pss signature from a pkcs #1 v1.5 key version", algorithm: "RSA_SIGN_PKCS1_2048_SHA256", published: rsaKey, signing: rsaKey, opts: &rsa.PSSOptions{Hash: crypto.SHA256}, wantSignErr: ErrUnsupportedAlgorithm},
		{name: "a pss salt kms does not make", algorithm: "RSA_SIGN_PSS_2048_SHA256", published: rsaKey, signing: rsaKey, opts: &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto, Hash: crypto.SHA256}, wantSignErr: ErrUnsupportedAlgorithm},
		{name: "another digest", algorithm: "EC_SIGN_P256_SHA256", published: ecdsaKey, signing: ecdsaKey, opts: crypto.SHA384, wantSignErr: ErrUnsupportedAlgorithm},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			client := testServer(t, fakeKms(t, testCase.algorithm, testCase.published, testCase.signing))
			signer, err := NewSigner(context.Background(), client, testKeyVersion)
			if testCase.wantNewErr != nil {
				if !errors.Is(err, testCase.wantNewErr) {
					t.Errorf("%s: new signer = %v, want %v", testCase.name, err, testCase.wantNewErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: new signer: %v", testCase.name, err)
			}
			publicKey, ok := signer.Public().(interface{ Equal(crypto.PublicKey) bool })
			if !ok || !publicKey.Equal(testCase.published.Public()) {
				t.Errorf("%s: public is not the published key", testCase.name)
			}

			signature, err := signer.Sign(rand.Reader, digest[:], testCase.opts)
			if testCase.wantSignErr != nil {
				if !errors.Is(err, testCase.wantSignErr) {
					t.Errorf("%s: sign = %v, want %v", testCase.name, err, testCase.wantSignErr)
				}
				return
			}
			if err != nil || len(signature) == 0 {
				t.Errorf("%s: sign = %x, %v", testCase.name, signature, err)
			}
		})
	}
}

// selfSigned is a certificate for key, signed by itself.
func selfSigned(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatalf("x509 create certificate: %v", err)
	}
	return der
}

// TestTlsCertificate authenticates a TLS client with a key version, through a server that requires a client certificate and so checks the CertificateVerify KMS signed.
func TestTlsCertificate(t *testing.T) {
	t.Parallel()

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa generate key: %v", err)
	}
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	serverCertificate := tls.Certificate{Certificate: [][]byte{selfSigned(t, serverKey)}, PrivateKey: serverKey}

	testCases := []struct {
		name          string
		algorithm     string
		key           crypto.Signer
		certifiedKey  crypto.Signer
		maxVersion    uint16
		wantErr       error
		wantHandshake bool
		wantScheme    tls.SignatureScheme
	}{
		{name: "rsa pss over tls 1.3", algorithm: "RSA_SIGN_PSS_2048_SHA256", key: rsaKey, certifiedKey: rsaKey, maxVersion: tls.VersionTLS13, wantHandshake: true, wantScheme: tls.PSSWithSHA256},
		{name: "rsa pss over tls 1.2", algorithm: "RSA_SIGN_PSS_2048_SHA256", key: rsaKey, certifiedKey: rsaKey, maxVersion: tls.VersionTLS12, wantHandshake: true, wantScheme: tls.PSSWithSHA256},
		{name: "ecdsa over tls 1.3", algorithm: "EC_SIGN_P256_SHA256", key: ecdsaKey, certifiedKey: ecdsaKey, maxVersion: tls.VersionTLS13, wantHandshake: true, wantScheme: tls.ECDSAWithP256AndSHA256},
		{name: "rsa pkcs #1 v1.5 over tls 1.2", algorithm: "RSA_SIGN_PKCS1_2048_SHA256", key: rsaKey, certifiedKey: rsaKey, maxVersion: tls.VersionTLS12, wantHandshake: true, wantScheme: tls.PKCS1WithSHA256},
		{name: "rsa pkcs #1 v1.5 over tls 1.3", algorithm: "RSA_SIGN_PKCS1_2048_SHA256", key: rsaKey, certifiedKey: rsaKey, maxVersion: tls.VersionTLS13, wantScheme: tls.PKCS1WithSHA256},
		{name: "a certificate for another key", algorithm: "EC_SIGN_P256_SHA256", key: ecdsaKey, certifiedKey: serverKey, wantErr: ErrCertificateMismatch},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			client := testServer(t, fakeKms(t, testCase.algorithm, testCase.key, testCase.key))
			signer, err := NewSigner(context.Background(), client, testKeyVersion)
			if err != nil {
				t.Fatalf("%s: new signer: %v", testCase.name, err)
			}
			if scheme := signer.SignatureScheme(); testCase.wantScheme != 0 && scheme != testCase.wantScheme {
				t.Errorf("%s: signature scheme = %v, want %v", testCase.name, scheme, testCase.wantScheme)
			}

			certificate, err := signer.TlsCertificate([][]byte{selfSigned(t, testCase.certifiedKey)})
			if testCase.wantErr != nil {
				if !errors.Is(err, testCase.wantErr) {
					t.Errorf("%s: tls certificate = %v, want %v", testCase.name, err, testCase.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: tls certificate: %v", testCase.name, err)
			}

			clientConn, serverConn := net.Pipe()
			tlsClient := tls.Client(clientConn, &tls.Config{
				Certificates:       []tls.Certificate{*certificate},
				InsecureSkipVerify: true, //nolint:gosec // The server is the test's own; what is checked is the client's certificate.
				MaxVersion:         testCase.maxVersion,
			})
			tlsServer := tls.Server(serverConn, &tls.Config{
				Certificates: []tls.Certificate{serverCertificate},
				ClientAuth:   tls.RequireAnyClientCert,
				MinVersion:   tls.VersionTLS12,
			})

			var serverErr error
			var waitGroup sync.WaitGroup
			waitGroup.Go(func() {
				serverErr = tlsServer.HandshakeContext(t.Context())
				_ = serverConn.Close()
			})
			clientErr := tlsClient.HandshakeContext(t.Context())
			_ = clientConn.Close()
			waitGroup.Wait()

			if !testCase.wantHandshake {
				if clientErr == nil && serverErr == nil {
					t.Errorf("%s: the handshake succeeded", testCase.name)
				}
				return
			}
			if clientErr != nil || serverErr != nil {
				t.Fatalf("%s: handshake: client %v, server %v", testCase.name, clientErr, serverErr)
			}
			peers := tlsServer.ConnectionState().PeerCertificates
			if len(peers) != 1 || !peers[0].Equal(certificate.Leaf) {
				t.Errorf("%s: the server did not see the client certificate", testCase.name)
			}
			if version := tlsServer.ConnectionState().Version; version != testCase.maxVersion {
				t.Errorf("%s: version = %x, want %x", testCase.name, version, testCase.maxVersion)
			}
		})
	}
}

func TestTlsCertificateArguments(t *testing.T) {
	t.Parallel()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	signer, err := NewSigner(context.Background(), testServer(t, fakeKms(t, "EC_SIGN_P256_SHA256", key, key)), testKeyVersion)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	testCases := []struct {
		name   string
		signer *Signer
		chain  [][]byte
	}{
		{name: "no signer", chain: [][]byte{selfSigned(t, key)}},
		{name: "no chain", signer: signer},
		{name: "not a certificate", signer: signer, chain: [][]byte{[]byte("not der")}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if _, err := testCase.signer.TlsCertificate(testCase.chain); err == nil {
				t.Errorf("%s: tls certificate succeeded", testCase.name)
			}
		})
	}
}

// contextKey carries a value through a construction context, to see it reach the signatures.
type contextKey struct{}

// TestSignerOutlivesItsConstructionContext signs after the context the Signer was made with is cancelled, as a Signer kept for
// later requests is: each signature still reaches KMS, under the construction context's values.
func TestSignerOutlivesItsConstructionContext(t *testing.T) {
	t.Parallel()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa generate key: %v", err)
	}
	client := testServer(t, fakeKms(t, "EC_SIGN_P256_SHA256", key, key))

	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "kept"))
	signer, err := NewSigner(ctx, client, testKeyVersion)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	cancel()

	for i := range 2 {
		digest := sha256.Sum256([]byte{byte(i)})
		signature, err := signer.Sign(rand.Reader, digest[:], crypto.SHA256)
		if err != nil || !ecdsa.VerifyASN1(&key.PublicKey, digest[:], signature) {
			t.Fatalf("sign %d after the construction context was cancelled: %x, %v", i, signature, err)
		}
	}
	if value, _ := signer.ctx.Value(contextKey{}).(string); value != "kept" {
		t.Errorf("the construction context's values were not kept: %q", value)
	}
}

func TestNewSignerArguments(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		client     *Client
		keyVersion string
	}{
		{name: "no client", keyVersion: testKeyVersion},
		{name: "no key version", client: NewClient()},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewSigner(context.Background(), testCase.client, testCase.keyVersion); err == nil {
				t.Errorf("%s: new signer succeeded", testCase.name)
			}
		})
	}
}
