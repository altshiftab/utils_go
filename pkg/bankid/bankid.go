// Package bankid is a client of BankID's relying party API, version 6.0: it starts an identification
// (auth) or a signature (sign), collects what came of it, and cancels it, and it computes the animated
// QR code's content.
//
// The API is reached over mutual TLS. The relying party presents the certificate its bank issued, and
// the server presents one issued by BankID's own SSL root rather than a public CA, so the client trusts
// that root alone. The service speaks HTTP/1.1 only, and takes "application/json" without parameters.
//
// What a request and a collected order carry is personal: a name, a personal identity number, an IP
// address. Every exchange is made private, so that an error carries neither body nor query; see
// fetch_config.WithPrivate.
//
// The QR code's secret, qrStartSecret, is the relying party's and BankID's: it stays with the backend,
// which hands the frontend the computed content, never the secret.
//
// Beside the client: the user messages BankID recommends for where an order stands
// (CollectMessage, ErrorMessage), what a completed order's signature says was signed
// (ReadSignedData), and when its OCSP response was produced (OcspProducedAt). Package
// bankid/testing stands in for the API in tests.
//
// See https://developers.bankid.com.
package bankid

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftHttpErrors "github.com/altshiftab/utils_go/pkg/http/errors"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config/retry_config"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config/retry_config/response_checker"
	altshiftHttpUtils "github.com/altshiftab/utils_go/pkg/http/utils"
)

// The API's base URLs. The test environment is open to anyone, with the test certificate BankID
// publishes, and test BankIDs issued for any personal identity number; the production one needs the
// certificate the relying party's bank issues.
const (
	ProductionUrl = "https://appapi2.bankid.com/rp/v6.0"
	TestUrl       = "https://appapi2.test.bankid.com/rp/v6.0"
)

// ProductionRootPem is the CA the production server's certificate is issued by, BankID SSL Root CA v1,
// valid until 2034-12-31. BankID asks that the issuer be trusted rather than the server's certificate,
// which it replaces.
//
//go:embed bankid_ssl_root_ca_v1.pem
var ProductionRootPem []byte

// TestRootPem is the CA the test server's certificate is issued by, Test BankID SSL Root CA v1 Test,
// valid until 2034-12-31.
//
//go:embed test_bankid_ssl_root_ca_v1_test.pem
var TestRootPem []byte

const (
	authPath    = "/auth"
	signPath    = "/sign"
	collectPath = "/collect"
	cancelPath  = "/cancel"

	// maxResponseSize bounds what is read of an answer. A collected order is the largest, its signature
	// and OCSP response a few kilobytes each.
	maxResponseSize = 1 << 20

	// defaultTimeout bounds an exchange whose context does not.
	defaultTimeout = 30 * time.Second
)

var (
	// ErrBadResponse is an answer that is not what the API says it answers.
	ErrBadResponse = errors.New("bad bankid response")
	// ErrNoRoot is root PEM with no certificate in it.
	ErrNoRoot = errors.New("no root certificate in the pem")
)

// Status is where an order stands.
type Status string

const (
	// StatusPending is an order still under way; its hint code says at what.
	StatusPending Status = "pending"
	// StatusComplete is an order the user completed; its completion data says who they are.
	StatusComplete Status = "complete"
	// StatusFailed is an order that ended without completing; its hint code says why. It is not to be
	// collected again.
	StatusFailed Status = "failed"
)

// HintCode says more of where an order stands. BankID adds codes without notice: one that is not
// among these is to be shown as a general message, RFA21 while the order is pending and RFA22 when it
// failed.
type HintCode string

// The hint codes of a pending order, with the user message (RFA) BankID recommends for each.
const (
	// HintCodeOutstandingTransaction is an order the app has not received yet: RFA13 where the app was
	// started automatically, RFA1 where it was not.
	HintCodeOutstandingTransaction HintCode = "outstandingTransaction"
	// HintCodeNoClient is an order the app has not received yet, the automatic start having failed or
	// the user not having started it: RFA1.
	HintCodeNoClient HintCode = "noClient"
	// HintCodeStarted is an app started with the autostart token that has found no usable BankID yet:
	// RFA15. The order goes on.
	HintCodeStarted HintCode = "started"
	// HintCodeUserMrtd is an app waiting for the user to read their passport or ID card: RFA23.
	HintCodeUserMrtd HintCode = "userMrtd"
	// HintCodeUserCallConfirm is an app waiting for the user to confirm that they are in a call with
	// the relying party.
	HintCodeUserCallConfirm HintCode = "userCallConfirm"
	// HintCodeUserSign is an app that has received the order: RFA9.
	HintCodeUserSign HintCode = "userSign"
	// HintCodeProcessing is an order signed whose signature is being processed: RFA21.
	HintCodeProcessing HintCode = "processing"
	// HintCodeUserStepUp is an app waiting for the user to choose how to confirm their identity: RFA25.
	HintCodeUserStepUp HintCode = "userStepUp"
	// HintCodeUserFace is an app waiting for the user's facial recognition: RFA24.
	HintCodeUserFace HintCode = "userFace"
)

// The hint codes of a failed order, with the user message BankID recommends for each.
const (
	// HintCodeExpiredTransaction is an order that expired: RFA8.
	HintCodeExpiredTransaction HintCode = "expiredTransaction"
	// HintCodeCertificateErr is a BankID blocked, invalid, or locked by a security code entered wrong
	// too many times: RFA16.
	HintCodeCertificateErr HintCode = "certificateErr"
	// HintCodeUserCancel is an order the user cancelled: RFA6.
	HintCodeUserCancel HintCode = "userCancel"
	// HintCodeCancelled is an order cancelled, or replaced by a new order for the same user: RFA3.
	HintCodeCancelled HintCode = "cancelled"
	// HintCodeStartFailed is an app that did not start, or a user who gave no BankID, in time: RFA17.
	HintCodeStartFailed HintCode = "startFailed"
	// HintCodeUserDeclinedCall is a user who said in the app that they are not in a call with the
	// relying party.
	HintCodeUserDeclinedCall HintCode = "userDeclinedCall"
	// HintCodeNotSupportedByUserApp is an app too old for what the order asks: the user is to update it.
	HintCodeNotSupportedByUserApp HintCode = "notSupportedByUserApp"
	// HintCodeMrtdVerificationFailed is a passport or ID card check that failed: RFA26.
	HintCodeMrtdVerificationFailed HintCode = "mrtdVerificationFailed"
	// HintCodeFacialRecognitionFailed is a facial recognition that failed: RFA27.
	HintCodeFacialRecognitionFailed HintCode = "facialRecognitionFailed"
	// HintCodeNfcNotSupportedByDevice is a device without NFC: RFA28.
	HintCodeNfcNotSupportedByDevice HintCode = "nfcNotSupportedByDevice"
	// HintCodeMultipleBankIdsOnDevice is a device with more than one BankID, which the order's feature
	// does not allow: RFA29.
	HintCodeMultipleBankIdsOnDevice HintCode = "multipleBankIdsOnDevice"
	// HintCodeStepUpFailed is an identity confirmation that failed: RFA30.
	HintCodeStepUpFailed HintCode = "stepUpFailed"
)

// Risk is BankID's assessment of an order, given where it was asked for with ReturnRisk.
type Risk string

const (
	// RiskLow is no or little risk found in what the order said.
	RiskLow Risk = "low"
	// RiskModerate is a risk that may call for the relying party to look further.
	RiskModerate Risk = "moderate"
	// RiskHigh is an order to be blocked: with the user's IP address and the web or app data given,
	// it is a sign that the channel between the relying party and the user is compromised.
	RiskHigh Risk = "high"
)

// The formats the user visible data may be given in.
const (
	UserVisibleDataFormatPlaintext        = "plaintext"
	UserVisibleDataFormatSimpleMarkdownV1 = "simpleMarkdownV1"
)

// The identity confirmations an order may ask for, in Requirement.StepUp.
const (
	// StepUpMrtd is the user's Swedish passport or national ID card, read by the app.
	StepUpMrtd = "mrtd"
	// StepUpFace is facial recognition against the user's passport photo. It is voluntary, so an order
	// cannot ask for it alone.
	StepUpFace = "face"
)

// The error codes of a refusal. BankID adds codes without notice: one that is not among these is to
// be shown as RFA22.
const (
	// ErrorCodeAlreadyInProgress is an order for a personal number that has one under way already: RFA4.
	ErrorCodeAlreadyInProgress = "alreadyInProgress"
	// ErrorCodeInvalidParameters is a request the API will not take, or an order collected after it
	// completed, failed or expired: the relying party's error, not to be shown as BankID's.
	ErrorCodeInvalidParameters = "invalidParameters"
	ErrorCodeUnauthorized      = "unauthorized"
	ErrorCodeNotFound          = "notFound"
	ErrorCodeMethodNotAllowed  = "methodNotAllowed"
	// ErrorCodeRequestTimeout is a request that took too long to send: RFA5, and not retried.
	ErrorCodeRequestTimeout       = "requestTimeout"
	ErrorCodeUnsupportedMediaType = "unsupportedMediaType"
	// ErrorCodeInternalError is BankID's own failure: RFA5, and not retried.
	ErrorCodeInternalError = "internalError"
	// ErrorCodeMaintenance is a service unavailable for a while: retried without telling the user, and
	// RFA5 if it lasts.
	ErrorCodeMaintenance = "maintenance"
)

// Error is a refusal: the HTTP status it came with, and the error code and details the API gave.
type Error struct {
	StatusCode int
	ErrorCode  string `json:"errorCode"`
	Details    string `json:"details"`
}

func (e *Error) Error() string {
	message := fmt.Sprintf("bankid refused the request with status %d", e.StatusCode)
	if e.ErrorCode != "" {
		message += ": " + e.ErrorCode
	}
	if e.Details != "" {
		message += " (" + e.Details + ")"
	}
	return message
}

// Requirement is what an order must be completed with.
type Requirement struct {
	// CardReader is "class1" or "class2", for a BankID on card; see CertificatePolicies.
	CardReader string `json:"cardReader,omitzero"`
	// CertificatePolicies are the kinds of BankID accepted, by policy OID; one wildcard is allowed from
	// the fifth position, as in "1.2.752.78.*".
	CertificatePolicies []string `json:"certificatePolicies,omitzero"`
	// Mrtd asks the user to confirm their identity with their passport or ID card. It cannot be given
	// with StepUp.
	Mrtd bool `json:"mrtd,omitzero"`
	// PersonalNumber is the only personal identity number, of 12 digits, that may complete the order.
	PersonalNumber string `json:"personalNumber,omitzero"`
	// PinCode asks for the security code even where the user has turned biometrics on.
	PinCode bool `json:"pinCode,omitzero"`
	// StepUp are the identity confirmations the user may choose between, StepUpMrtd and StepUpFace;
	// StepUpFace may not be the only one.
	StepUp []string `json:"stepUp,omitzero"`
}

// Web is what a web page that starts an order knows of the browser, for BankID's risk assessment.
type Web struct {
	// DeviceIdentifier names the browser across sessions: a cookie of its own, or a hash of one, and
	// never the session cookie.
	DeviceIdentifier string `json:"deviceIdentifier,omitzero"`
	// ReferringDomain is the domain that starts the app, lower case and in punycode.
	ReferringDomain string `json:"referringDomain,omitzero"`
	UserAgent       string `json:"userAgent,omitzero"`
}

// App is what an app that starts an order knows of itself and its device, for BankID's risk
// assessment.
type App struct {
	// AppIdentifier is the package name on Android and the bundle identifier on iOS.
	AppIdentifier    string `json:"appIdentifier,omitzero"`
	DeviceOs         string `json:"deviceOS,omitzero"`
	DeviceIdentifier string `json:"deviceIdentifier,omitzero"`
	DeviceModelName  string `json:"deviceModelName,omitzero"`
}

// OrderRequest is an identification or a signature to start.
type OrderRequest struct {
	// EndUserIp is the user's address as the relying party sees it: the device's, not a proxy's
	// between them. BankID's risk assessment rests on it.
	EndUserIp string
	// UserVisibleData is the text the user is shown, which a signature requires. It is given as text:
	// the client encodes it.
	UserVisibleData string
	// UserVisibleDataFormat is UserVisibleDataFormatSimpleMarkdownV1 for formatted text; empty is
	// plain text.
	UserVisibleDataFormat string
	// UserNonVisibleData is data signed without being shown, such as the digest of the document the
	// text names.
	UserNonVisibleData []byte
	Requirement        *Requirement
	// ReturnUrl is where the app sends the user once an order started on the same device is done. It
	// should carry a nonce of the session, for the page it opens to check that the device that comes
	// back is the one that started the order.
	ReturnUrl string
	// ReturnRisk asks for BankID's assessment of the order with its completion data.
	ReturnRisk bool
	// Web or App, not both, says more of where the order was started from.
	Web *Web
	App *App
}

// orderRequest is an OrderRequest as the API takes it.
type orderRequest struct {
	EndUserIp             string       `json:"endUserIp"`
	UserVisibleData       string       `json:"userVisibleData,omitzero"`
	UserVisibleDataFormat string       `json:"userVisibleDataFormat,omitzero"`
	UserNonVisibleData    string       `json:"userNonVisibleData,omitzero"`
	Requirement           *Requirement `json:"requirement,omitzero"`
	ReturnUrl             string       `json:"returnUrl,omitzero"`
	ReturnRisk            bool         `json:"returnRisk,omitzero"`
	Web                   *Web         `json:"web,omitzero"`
	App                   *App         `json:"app,omitzero"`
}

func validationError(format string, arguments ...any) error {
	return altshiftErrors.NewWithTrace(fmt.Errorf("%w: %s", altshiftErrors.ErrValidationError, fmt.Sprintf(format, arguments...)))
}

// wire checks the request for what the API would refuse it for, of what its documentation states as
// rules rather than limits, and returns it as the API takes it.
func (request *OrderRequest) wire(visibleDataRequired bool) (*orderRequest, error) {
	if request == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("order request"))
	}

	if request.EndUserIp == "" {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %w", altshiftErrors.ErrValidationError, empty_error.New("end user ip")))
	}
	// Not quoting the address, which is the user's.
	if _, err := netip.ParseAddr(request.EndUserIp); err != nil {
		return nil, validationError("the end user ip is not an ip address")
	}

	if visibleDataRequired && request.UserVisibleData == "" {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %w", altshiftErrors.ErrValidationError, empty_error.New("user visible data")))
	}
	switch request.UserVisibleDataFormat {
	case "", UserVisibleDataFormatPlaintext, UserVisibleDataFormatSimpleMarkdownV1:
	default:
		return nil, validationError("unknown user visible data format %q", request.UserVisibleDataFormat)
	}
	if request.UserVisibleDataFormat != "" && request.UserVisibleData == "" {
		return nil, validationError("a user visible data format without user visible data")
	}

	if request.Web != nil && request.App != nil {
		return nil, validationError("both web and app")
	}
	if web := request.Web; web != nil {
		if *web == (Web{}) {
			return nil, validationError("web without a member")
		}
		if web.ReferringDomain != "" && strings.Trim(web.ReferringDomain, "0123456789abcdefghijklmnopqrstuvwxyz.-") != "" {
			return nil, validationError("the referring domain is not lower case punycode")
		}
	}
	if app := request.App; app != nil && *app == (App{}) {
		return nil, validationError("app without a member")
	}

	if requirement := request.Requirement; requirement != nil {
		if requirement.Mrtd && len(requirement.StepUp) != 0 {
			return nil, validationError("both mrtd and step up")
		}
		for _, stepUp := range requirement.StepUp {
			if stepUp != StepUpMrtd && stepUp != StepUpFace {
				return nil, validationError("unknown step up %q", stepUp)
			}
		}
		if len(requirement.StepUp) != 0 && !slices.Contains(requirement.StepUp, StepUpMrtd) {
			return nil, validationError("facial recognition as the only step up")
		}
		if personalNumber := requirement.PersonalNumber; personalNumber != "" {
			if len(personalNumber) != 12 || strings.Trim(personalNumber, "0123456789") != "" {
				return nil, validationError("the personal number is not of 12 digits")
			}
		}
	}

	wire := &orderRequest{
		EndUserIp:             request.EndUserIp,
		UserVisibleDataFormat: request.UserVisibleDataFormat,
		Requirement:           request.Requirement,
		ReturnUrl:             request.ReturnUrl,
		ReturnRisk:            request.ReturnRisk,
		Web:                   request.Web,
		App:                   request.App,
	}
	if request.UserVisibleData != "" {
		wire.UserVisibleData = base64.StdEncoding.EncodeToString([]byte(request.UserVisibleData))
	}
	if len(request.UserNonVisibleData) != 0 {
		wire.UserNonVisibleData = base64.StdEncoding.EncodeToString(request.UserNonVisibleData)
	}

	return wire, nil
}

// Order is an order started: the reference it is collected and cancelled by, and what starts the app.
type Order struct {
	OrderRef string `json:"orderRef"`
	// AutoStartToken starts the app on the device the order was started from.
	AutoStartToken string `json:"autoStartToken"`
	// QrStartToken and QrStartSecret make the animated QR code that starts the app on another device;
	// see QrData. The secret is not to leave the backend.
	QrStartToken  string `json:"qrStartToken"`
	QrStartSecret string `json:"qrStartSecret"`
	// StartedAt is when the answer arrived, by the client's clock: the time the QR code counts from.
	StartedAt time.Time `json:"-"`
}

// User is who completed an order.
type User struct {
	// PersonalNumber is the user's Swedish personal identity number, of 12 digits.
	PersonalNumber string `json:"personalNumber"`
	Name           string `json:"name"`
	GivenName      string `json:"givenName"`
	Surname        string `json:"surname"`
}

// Device is the device an order was completed on.
type Device struct {
	// IpAddress is the device's address as BankID saw it. For an order started with the autostart
	// token, it is to match the one the relying party saw the order started from.
	IpAddress string `json:"ipAddress"`
	// Uhi is the app's identifier of the device's hardware.
	Uhi string `json:"uhi,omitzero"`
}

// StepUpResult is the identity confirmations an order was completed with.
type StepUpResult struct {
	Mrtd bool `json:"mrtd,omitzero"`
	Face bool `json:"face,omitzero"`
}

// CompletionData is what a completed order says of its user, and the evidence of it, which the
// relying party is to keep: BankID keeps none.
type CompletionData struct {
	User   *User   `json:"user"`
	Device *Device `json:"device,omitzero"`
	// BankIdIssueDate is when the user's BankID was issued, as YYYY-MM-DDZ.
	BankIdIssueDate string        `json:"bankIdIssueDate,omitzero"`
	StepUp          *StepUpResult `json:"stepUp,omitzero"`
	// Signature is the user's XML signature, base64-encoded as the API gives it: the OCSP response's
	// nonce is computed over this encoding, not over the XML.
	Signature string `json:"signature"`
	// OcspResponse is the DER OCSP response on the user's certificate, base64-encoded.
	OcspResponse string `json:"ocspResponse"`
	// Risk is BankID's assessment, where ReturnRisk asked for it and it could be made.
	Risk Risk `json:"risk,omitzero"`
}

// CollectResponse is where an order stands.
type CollectResponse struct {
	OrderRef string   `json:"orderRef"`
	Status   Status   `json:"status"`
	HintCode HintCode `json:"hintCode,omitzero"`
	// CompletionData is a completed order's.
	CompletionData *CompletionData `json:"completionData,omitzero"`
	// Raw is the answer as the API sent it, which a completed order's evidence is best kept as.
	Raw []byte `json:"-"`
}

// QrData is the content of the animated QR code: "bankid", the start token, the whole seconds since
// the order was started, and their HMAC-SHA256 under the start secret in hex, joined by dots. It is to
// be computed anew every second, not ahead of time.
func QrData(qrStartToken string, qrStartSecret string, elapsed time.Duration) string {
	seconds := strconv.FormatInt(int64(max(elapsed, 0)/time.Second), 10)
	mac := hmac.New(sha256.New, []byte(qrStartSecret))
	// A hash's Write does not fail.
	_, _ = mac.Write([]byte(seconds))
	return strings.Join([]string{"bankid", qrStartToken, seconds, hex.EncodeToString(mac.Sum(nil))}, ".")
}

// NewHttpClient returns an HTTP client that presents certificate, the relying party's, and trusts a
// server only by the roots in rootPem, ProductionRootPem or TestRootPem. It speaks HTTP/1.1 alone, at
// TLS 1.2 or later.
//
// tls.X509KeyPair makes the certificate out of PEM; given one PEM holding both, the certificate and
// an unencrypted key, it takes each from the same bytes. BankID hands out PKCS#12, which openssl
// converts: openssl pkcs12 -in rp.p12 -nodes.
//
// A proxy named in the environment is used as http.DefaultTransport uses it: one that tunnels does
// not come between the client and the server's authentication, and one that intercepts TLS fails it.
func NewHttpClient(certificate *tls.Certificate, rootPem []byte) (*http.Client, error) {
	if certificate == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("certificate"))
	}
	if len(certificate.Certificate) == 0 {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("certificate"))
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(rootPem) {
		return nil, altshiftErrors.NewWithTrace(ErrNoRoot)
	}

	protocols := &http.Protocols{}
	protocols.SetHTTP1(true)

	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok || defaultTransport == nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: the default transport is a %T", altshiftErrors.ErrValidationError, http.DefaultTransport))
	}
	transport := defaultTransport.Clone()
	transport.Protocols = protocols
	transport.ForceAttemptHTTP2 = false
	transport.TLSClientConfig = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      roots,
		Certificates: []tls.Certificate{*certificate},
	}

	return &http.Client{Transport: transport, Timeout: defaultTimeout}, nil
}

// Client is a client of the API at Url.
type Client struct {
	// Url is the API's base: ProductionUrl or TestUrl.
	Url string
	// HttpClient presents the relying party's certificate; see NewHttpClient.
	HttpClient *http.Client
	// FetchOptions are added to each exchange's own, after them.
	FetchOptions []fetch_config.Option
	// Now is the clock an order's start is read by; nil is time.Now.
	Now func() time.Time
}

// New returns a client of the API at url, presenting certificate and trusting the server by rootPem;
// see NewHttpClient.
func New(url string, certificate *tls.Certificate, rootPem []byte) (*Client, error) {
	if url == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("url"))
	}

	httpClient, err := NewHttpClient(certificate, rootPem)
	if err != nil {
		return nil, fmt.Errorf("new http client: %w", err)
	}

	return &Client{Url: url, HttpClient: httpClient}, nil
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// maintenanceRetry retries a service down for maintenance, as BankID asks, and nothing else: an
// internal error or a timeout is not to be retried, and a request whose answer was lost may have
// started an order that a second would cancel.
var maintenanceRetry = retry_config.New(
	retry_config.WithResponseChecker(
		response_checker.New(
			func(response *http.Response, _ []byte, _ error) bool {
				return response != nil && response.StatusCode == http.StatusServiceUnavailable
			},
		),
	),
)

func badResponse(format string, arguments ...any) error {
	return altshiftErrors.NewWithTrace(fmt.Errorf("%w: %s", ErrBadResponse, fmt.Sprintf(format, arguments...)))
}

// post sends body to the API's path and returns the answer, or the refusal as an *Error.
func (c *Client) post(ctx context.Context, path string, body any) ([]byte, error) {
	if c == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("bankid client"))
	}
	if c.Url == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bankid url"))
	}
	if c.HttpClient == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("bankid http client"))
	}

	requestData, err := json.Marshal(body)
	if err != nil {
		// Without the body, which is the user's.
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("json marshal (%s request): %w", path, err))
	}

	options := append(
		[]fetch_config.Option{
			fetch_config.WithMethod(http.MethodPost),
			// Exactly this: a charset parameter gets a 415.
			fetch_config.WithHeaders(map[string]string{"Content-Type": "application/json", "Accept": "application/json"}),
			fetch_config.WithBody(requestData),
			fetch_config.WithHttpClient(c.HttpClient),
			fetch_config.WithMaxResponseBodySize(maxResponseSize),
			fetch_config.WithRetryConfig(maintenanceRetry),
			fetch_config.WithPrivate(true),
		},
		c.FetchOptions...,
	)

	url := strings.TrimSuffix(c.Url, "/") + path
	response, responseData, err := altshiftHttpUtils.Fetch(ctx, url, options...)
	if err != nil {
		if _, ok := errors.AsType[*altshiftHttpErrors.Non2xxStatusCodeError](err); ok && response != nil {
			refusal := &Error{}
			// A refusal the API did not explain keeps its status alone; 405 says nothing, for one.
			if len(responseData) != 0 {
				_ = json.Unmarshal(responseData, refusal)
			}
			refusal.StatusCode = response.StatusCode
			return nil, altshiftErrors.New(fmt.Errorf("fetch (%s): %w: %w", path, refusal, err))
		}
		return nil, altshiftErrors.New(fmt.Errorf("fetch (%s): %w", path, err))
	}

	return responseData, nil
}

// start starts an order at path.
func (c *Client) start(ctx context.Context, path string, request *OrderRequest, visibleDataRequired bool) (*Order, error) {
	wire, err := request.wire(visibleDataRequired)
	if err != nil {
		return nil, fmt.Errorf("order request wire: %w", err)
	}

	responseData, err := c.post(ctx, path, wire)
	if err != nil {
		return nil, fmt.Errorf("post: %w", err)
	}
	startedAt := c.now()

	order := &Order{}
	if err := json.Unmarshal(responseData, order); err != nil {
		return nil, badResponse("json unmarshal (%s response): %v", path, err)
	}
	if order.OrderRef == "" || order.AutoStartToken == "" || order.QrStartToken == "" || order.QrStartSecret == "" {
		return nil, badResponse("the %s response lacks a reference or a token", path)
	}
	order.StartedAt = startedAt

	return order, nil
}

// Auth starts an identification. The user visible data is optional.
func (c *Client) Auth(ctx context.Context, request *OrderRequest) (*Order, error) {
	return c.start(ctx, authPath, request, false)
}

// Sign starts a signature of the user visible data, and of the non-visible data with it.
func (c *Client) Sign(ctx context.Context, request *OrderRequest) (*Order, error) {
	return c.start(ctx, signPath, request, true)
}

type orderReference struct {
	OrderRef string `json:"orderRef"`
}

// Collect returns where the order stands. A pending order is to be collected again two seconds
// later; a failed one not at all. An order is collected for a few minutes after it ends, and is then
// refused with ErrorCodeInvalidParameters.
func (c *Client) Collect(ctx context.Context, orderRef string) (*CollectResponse, error) {
	if orderRef == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("order ref"))
	}

	responseData, err := c.post(ctx, collectPath, &orderReference{OrderRef: orderRef})
	if err != nil {
		return nil, fmt.Errorf("post: %w", err)
	}

	collected := &CollectResponse{}
	if err := json.Unmarshal(responseData, collected); err != nil {
		return nil, badResponse("json unmarshal (collect response): %v", err)
	}
	if collected.OrderRef != orderRef {
		return nil, badResponse("the collect response is of another order")
	}
	switch collected.Status {
	case StatusPending, StatusFailed:
	case StatusComplete:
		completion := collected.CompletionData
		if completion == nil || completion.User == nil || completion.User.PersonalNumber == "" || completion.Signature == "" || completion.OcspResponse == "" {
			return nil, badResponse("a complete order without its user, signature or ocsp response")
		}
	default:
		return nil, badResponse("unknown status %q", collected.Status)
	}
	collected.Raw = responseData

	return collected, nil
}

// Cancel cancels an order under way. Collected afterwards, it is refused with
// ErrorCodeInvalidParameters.
func (c *Client) Cancel(ctx context.Context, orderRef string) error {
	if orderRef == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("order ref"))
	}

	if _, err := c.post(ctx, cancelPath, &orderReference{OrderRef: orderRef}); err != nil {
		return fmt.Errorf("post: %w", err)
	}

	return nil
}
