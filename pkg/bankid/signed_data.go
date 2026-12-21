package bankid

import (
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
)

// ErrBadSignature is a signature or an OCSP response that cannot be read as BankID's signature
// profile and RFC 6960 describe them.
var ErrBadSignature = errors.New("bad bankid signature")

func badSignature(format string, arguments ...any) error {
	return altshiftErrors.NewWithTrace(fmt.Errorf("%w: %s", ErrBadSignature, fmt.Sprintf(format, arguments...)))
}

// SignedData is what a completed order's signature says the user saw and signed: the user visible
// data as the relying party sent it, whatever the app made of its format, and the non-visible data.
type SignedData struct {
	UserVisibleData string
	// UserVisibleDataFormat is the format the visible data was sent in, empty for plain text sent
	// without one.
	UserVisibleDataFormat string
	UserNonVisibleData    []byte
}

// signedDataId is the Id BankID's signature profile gives the element the signature's reference
// covers.
const signedDataId = "bidSignedData"

type xmlSignature struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2000/09/xmldsig# Signature"`
	Objects []xmlObject `xml:"Object"`
}

type xmlObject struct {
	SignedData []*xmlSignedData `xml:"bankIdSignedData"`
}

type xmlSignedData struct {
	Id                string            `xml:"Id,attr"`
	UsrVisibleData    []*xmlVisibleData `xml:"usrVisibleData"`
	UsrNonVisibleData []string          `xml:"usrNonVisibleData"`
}

type xmlVisibleData struct {
	Charset string `xml:"charset,attr"`
	Format  string `xml:"format,attr"`
	Value   string `xml:",chardata"`
}

// ReadSignedData reads what signature, a completion's base64-encoded XML signature, says was signed,
// so that a relying party can hold it to what it sent.
//
// It does not verify the signature: BankID verified it before completing the order, and the signature
// is the relying party's to keep as evidence of that, not to check again. What it reads is the one
// bankIdSignedData element the signature profile puts in the signature's Object, and it refuses a
// signature with any other number of them, so that what it reads is the element the signature covers.
func ReadSignedData(signature string) (*SignedData, error) {
	if signature == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("signature"))
	}

	document, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return nil, badSignature("the signature is not base64")
	}

	var parsed xmlSignature
	if err := xml.Unmarshal(document, &parsed); err != nil {
		return nil, badSignature("the signature is not an xml signature: %v", err)
	}

	var signedData []*xmlSignedData
	for _, object := range parsed.Objects {
		signedData = append(signedData, object.SignedData...)
	}
	if len(signedData) != 1 {
		return nil, badSignature("%d bankIdSignedData elements, not one", len(signedData))
	}
	element := signedData[0]
	if element.Id != signedDataId {
		return nil, badSignature("the bankIdSignedData element's id is not %q", signedDataId)
	}
	if len(element.UsrVisibleData) > 1 || len(element.UsrNonVisibleData) > 1 {
		return nil, badSignature("more than one usrVisibleData or usrNonVisibleData element")
	}

	result := &SignedData{}
	if len(element.UsrVisibleData) == 1 {
		visible := element.UsrVisibleData[0]
		if visible.Charset != "" && visible.Charset != "UTF-8" {
			return nil, badSignature("the user visible data's charset is %q", visible.Charset)
		}
		text, err := base64.StdEncoding.DecodeString(visible.Value)
		if err != nil {
			return nil, badSignature("the user visible data is not base64")
		}
		result.UserVisibleData = string(text)
		result.UserVisibleDataFormat = visible.Format
	}
	if len(element.UsrNonVisibleData) == 1 {
		data, err := base64.StdEncoding.DecodeString(element.UsrNonVisibleData[0])
		if err != nil {
			return nil, badSignature("the user non-visible data is not base64")
		}
		result.UserNonVisibleData = data
	}

	return result, nil
}

// idPkixOcspBasic is the OID of a basic OCSP response, RFC 6960 4.2.1.
var idPkixOcspBasic = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 48, 1, 1}

type ocspResponse struct {
	Status   asn1.Enumerated
	Response ocspResponseBytes `asn1:"explicit,tag:0,optional"`
}

type ocspResponseBytes struct {
	Type     asn1.ObjectIdentifier
	Response []byte
}

type basicOcspResponse struct {
	ResponseData       ocspResponseData
	SignatureAlgorithm pkix.AlgorithmIdentifier
	Signature          asn1.BitString
	Certificates       []asn1.RawValue `asn1:"explicit,tag:0,optional"`
}

type ocspResponseData struct {
	Version     int `asn1:"optional,explicit,default:0,tag:0"`
	ResponderId asn1.RawValue
	ProducedAt  time.Time `asn1:"generalized"`
	Responses   []asn1.RawValue
	Extensions  []pkix.Extension `asn1:"optional,explicit,tag:1"`
}

// OcspProducedAt is when BankID's OCSP responder signed the OCSP response of a completion, the
// base64-encoded DER response CompletionData carries: the time BankID put its name to the user's
// certificate being good, made as the order completed. It is the time to give a signature, where the
// time the relying party collected the order is only when it learned of it.
//
// It reads the response; it does not verify the responder's signature.
func OcspProducedAt(ocspResponseBase64 string) (time.Time, error) {
	if ocspResponseBase64 == "" {
		return time.Time{}, altshiftErrors.NewWithTrace(empty_error.New("ocsp response"))
	}

	der, err := base64.StdEncoding.DecodeString(ocspResponseBase64)
	if err != nil {
		return time.Time{}, badSignature("the ocsp response is not base64")
	}

	var response ocspResponse
	rest, err := asn1.Unmarshal(der, &response)
	if err != nil {
		return time.Time{}, badSignature("the ocsp response is not der: %v", err)
	}
	if len(rest) != 0 {
		return time.Time{}, badSignature("trailing data after the ocsp response")
	}
	// successful(0), RFC 6960 4.2.1.
	if response.Status != 0 {
		return time.Time{}, badSignature("the ocsp response's status is %d, not successful", response.Status)
	}
	if !response.Response.Type.Equal(idPkixOcspBasic) {
		return time.Time{}, badSignature("the ocsp response is not a basic one")
	}

	var basic basicOcspResponse
	rest, err = asn1.Unmarshal(response.Response.Response, &basic)
	if err != nil {
		return time.Time{}, badSignature("the basic ocsp response is not der: %v", err)
	}
	if len(rest) != 0 {
		return time.Time{}, badSignature("trailing data after the basic ocsp response")
	}
	if basic.ResponseData.ProducedAt.IsZero() {
		return time.Time{}, badSignature("the ocsp response has no producedAt")
	}

	return basic.ResponseData.ProducedAt.UTC(), nil
}
