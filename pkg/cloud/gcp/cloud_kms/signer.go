package cloud_kms

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"slices"

	altshiftCrypto "github.com/altshiftab/utils_go/pkg/crypto"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
)

// signerAlgorithms are the key algorithms a Signer takes, those that sign a SHA-256 digest, which is what AsymmetricSign sends, with the TLS signature scheme each makes.
//
// ECDSA and RSA PKCS #1 v1.5 are what a CMS signature names. RSA-PSS is what TLS 1.3 takes from an RSA key in a CertificateVerify, which PKCS #1 v1.5 is not allowed in, so a client certificate whose key is RSA and kept in KMS needs a PSS key version. KMS signs PSS with a salt as long as the digest, which is the salt TLS 1.3 asks for.
var signerAlgorithms = map[string]tls.SignatureScheme{
	"EC_SIGN_P256_SHA256":        tls.ECDSAWithP256AndSHA256,
	"RSA_SIGN_PKCS1_2048_SHA256": tls.PKCS1WithSHA256,
	"RSA_SIGN_PKCS1_3072_SHA256": tls.PKCS1WithSHA256,
	"RSA_SIGN_PKCS1_4096_SHA256": tls.PKCS1WithSHA256,
	"RSA_SIGN_PSS_2048_SHA256":   tls.PSSWithSHA256,
	"RSA_SIGN_PSS_3072_SHA256":   tls.PSSWithSHA256,
	"RSA_SIGN_PSS_4096_SHA256":   tls.PSSWithSHA256,
}

var (
	ErrUnsupportedAlgorithm = errors.New("unsupported key algorithm")
	ErrSignatureInvalid     = errors.New("the signature does not verify under the key's public half")
	ErrCertificateMismatch  = errors.New("the certificate is not for the key version")
)

// Signer is a crypto.Signer whose private key is a Cloud KMS asymmetric signing key version, which never leaves KMS.
type Signer struct {
	client     *Client
	keyVersion string
	publicKey  crypto.PublicKey
	// scheme is the TLS signature scheme of the key version's algorithm, which also says whether an RSA key signs PSS.
	scheme tls.SignatureScheme
	// ctx is what Sign calls KMS under, since crypto.Signer's Sign takes no context: the construction context's values, without its cancellation.
	ctx context.Context //nolint:containedctx // crypto.Signer has no context of its own.
}

// NewSigner reads the key version's public half and algorithm, and refuses an algorithm a Signer cannot sign with.
//
// ctx bounds the reading of the public half. Sign, which takes no context, calls KMS under ctx's values with its cancellation and deadline dropped (context.WithoutCancel): a Signer outlives the request it was made in, and one kept for later signatures would otherwise fail every one of them once that request ended. A Sign is bounded by the client's HTTP timeout instead.
func NewSigner(ctx context.Context, client *Client, keyVersion string) (*Signer, error) {
	if client == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("cloud kms client"))
	}
	if keyVersion == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("key version"))
	}

	publicKey, err := client.GetPublicKey(ctx, keyVersion)
	if err != nil {
		return nil, fmt.Errorf("get public key: %w", err)
	}
	scheme, ok := signerAlgorithms[publicKey.Algorithm]
	if !ok {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %q", ErrUnsupportedAlgorithm, publicKey.Algorithm), keyVersion)
	}

	parsed, err := altshiftCrypto.PublicKeyFromPem[crypto.PublicKey](publicKey.Pem)
	if err != nil {
		return nil, fmt.Errorf("public key from pem: %w", err)
	}
	_, isEcdsa := parsed.(*ecdsa.PublicKey)
	_, isRsa := parsed.(*rsa.PublicKey)
	if isEcdsa != (scheme == tls.ECDSAWithP256AndSHA256) || isEcdsa == isRsa {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a %T public key under %q", ErrUnsupportedAlgorithm, parsed, publicKey.Algorithm), keyVersion)
	}

	return &Signer{client: client, keyVersion: keyVersion, publicKey: parsed, scheme: scheme, ctx: context.WithoutCancel(ctx)}, nil
}

// Public returns the key version's public half.
func (s *Signer) Public() crypto.PublicKey {
	return s.publicKey
}

// SignatureScheme is the TLS signature scheme the key version signs with. A tls.Certificate whose PrivateKey is the Signer must be restricted to it, as TlsCertificate does: a key version signs one digest and one padding, and Go's TLS would otherwise pick another it believes an RSA key can make.
func (s *Signer) SignatureScheme() tls.SignatureScheme {
	return s.scheme
}

// pss reports whether the key version is RSA signing PSS.
func (s *Signer) pss() bool {
	return s.scheme == tls.PSSWithSHA256
}

// Sign signs a SHA-256 digest in KMS, and checks the signature against the public half before returning it, so a corrupted answer is never passed on as a signature.
//
// The options must name the padding the key version signs with: *rsa.PSSOptions for a PSS key, with the salt as long as the digest (rsa.PSSSaltLengthEqualsHash or 32), and plain crypto.SHA256 for any other. A PSS key never answers a request for PKCS #1 v1.5, nor the other way round, since the signature would not be the one asked for.
func (s *Signer) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if s == nil || s.client == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("cloud kms signer"))
	}
	if opts == nil || opts.HashFunc() != crypto.SHA256 {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: only a SHA-256 digest is signed", ErrUnsupportedAlgorithm))
	}
	pssOptions, pss := opts.(*rsa.PSSOptions)
	switch {
	case pss && !s.pss():
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: the key does not sign PSS", ErrUnsupportedAlgorithm), s.keyVersion)
	case !pss && s.pss():
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: the key signs PSS only", ErrUnsupportedAlgorithm), s.keyVersion)
	case pss && pssOptions.SaltLength != rsa.PSSSaltLengthEqualsHash && pssOptions.SaltLength != crypto.SHA256.Size():
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: KMS signs PSS with a salt as long as the digest, not %d", ErrUnsupportedAlgorithm, pssOptions.SaltLength), s.keyVersion)
	}

	signature, err := s.client.AsymmetricSign(s.ctx, s.keyVersion, digest)
	if err != nil {
		return nil, fmt.Errorf("asymmetric sign: %w", err)
	}

	switch key := s.publicKey.(type) {
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(key, digest, signature) {
			return nil, altshiftErrors.NewWithTrace(ErrSignatureInvalid, s.keyVersion)
		}
	case *rsa.PublicKey:
		var err error
		if s.pss() {
			err = rsa.VerifyPSS(key, crypto.SHA256, digest, signature, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		} else {
			err = rsa.VerifyPKCS1v15(key, crypto.SHA256, digest, signature)
		}
		if err != nil {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %w", ErrSignatureInvalid, err), s.keyVersion)
		}
	}
	return signature, nil
}

// TlsCertificate is a TLS certificate whose private key is the key version, for a client certificate kept in KMS: chain is the DER certificates, the leaf first, the leaf being for the key version's public half.
//
// It allows only the signature scheme the key version makes. An RSA PKCS #1 v1.5 key therefore authenticates over TLS 1.2 alone, TLS 1.3 taking RSA-PSS only; use a PSS or an ECDSA key version for TLS 1.3.
func (s *Signer) TlsCertificate(chain [][]byte) (*tls.Certificate, error) {
	if s == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("cloud kms signer"))
	}
	if len(chain) == 0 {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("certificate chain"))
	}

	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("x509 parse certificate: %w", err))
	}
	publicKey, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !publicKey.Equal(s.publicKey) {
		return nil, altshiftErrors.NewWithTrace(ErrCertificateMismatch, s.keyVersion)
	}

	return &tls.Certificate{
		Certificate:                  slices.Clone(chain),
		PrivateKey:                   s,
		SupportedSignatureAlgorithms: []tls.SignatureScheme{s.scheme},
		Leaf:                         leaf,
	}, nil
}
