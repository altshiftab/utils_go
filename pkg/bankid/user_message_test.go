package bankid

import (
	"errors"
	"fmt"
	"testing"
)

// errNoAnswer stands for a request that never reached BankID.
var errNoAnswer = errors.New("dial tcp: connection refused")

func TestCollectMessage(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		response *CollectResponse
		launch   Launch
		want     MessageName
	}{
		{name: "no response"},
		{name: "complete", response: &CollectResponse{Status: StatusComplete}},
		{name: "outstanding, qr code", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeOutstandingTransaction}, launch: LaunchQrCode, want: Rfa1},
		{name: "outstanding, autostarted", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeOutstandingTransaction}, launch: LaunchAutoStartMobile, want: Rfa13},
		{name: "no client", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeNoClient}, launch: LaunchAutoStartMobile, want: Rfa1},
		{name: "started on a computer", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeStarted}, launch: LaunchAutoStartComputer, want: Rfa15A},
		{name: "started on a phone", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeStarted}, launch: LaunchAutoStartMobile, want: Rfa15B},
		{name: "user sign", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeUserSign}, want: Rfa9},
		{name: "processing", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeProcessing}, want: Rfa21},
		{name: "user mrtd", response: &CollectResponse{Status: StatusPending, HintCode: HintCodeUserMrtd}, want: Rfa23},
		{name: "a pending code added since", response: &CollectResponse{Status: StatusPending, HintCode: "somethingNew"}, want: Rfa21},
		{name: "start failed, qr code", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeStartFailed}, launch: LaunchQrCode, want: Rfa17B},
		{name: "start failed, autostarted", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeStartFailed}, launch: LaunchAutoStartComputer, want: Rfa17A},
		{name: "expired", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeExpiredTransaction}, want: Rfa8},
		{name: "certificate error", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeCertificateErr}, want: Rfa16},
		{name: "user cancel", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeUserCancel}, want: Rfa6},
		{name: "cancelled", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeCancelled}, want: Rfa3},
		{name: "step-up failed", response: &CollectResponse{Status: StatusFailed, HintCode: HintCodeStepUpFailed}, want: Rfa30},
		{name: "a failure added since", response: &CollectResponse{Status: StatusFailed, HintCode: "somethingNew"}, want: Rfa22},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := CollectMessage(testCase.response, testCase.launch)
			if testCase.want == "" {
				if got != nil {
					t.Errorf("%s: CollectMessage() = %s, want none", testCase.name, got.Name)
				}
				return
			}
			if got == nil || got.Name != testCase.want {
				t.Errorf("%s: CollectMessage() = %+v, want %s", testCase.name, got, testCase.want)
			}
		})
	}
}

// TestHintCodesHaveMessages holds every hint code the package names to a message of its own, so that
// one added to the constants is not left to the general message by mistake.
func TestHintCodesHaveMessages(t *testing.T) {
	t.Parallel()

	pending := []HintCode{
		HintCodeOutstandingTransaction, HintCodeNoClient, HintCodeStarted, HintCodeUserMrtd, HintCodeUserCallConfirm,
		HintCodeUserSign, HintCodeProcessing, HintCodeUserStepUp, HintCodeUserFace,
	}
	failed := []HintCode{
		HintCodeExpiredTransaction, HintCodeCertificateErr, HintCodeUserCancel, HintCodeCancelled, HintCodeStartFailed,
		HintCodeUserDeclinedCall, HintCodeNotSupportedByUserApp, HintCodeMrtdVerificationFailed,
		HintCodeFacialRecognitionFailed, HintCodeNfcNotSupportedByDevice, HintCodeMultipleBankIdsOnDevice, HintCodeStepUpFailed,
	}

	for _, hintCode := range pending {
		_, mapped := pendingMessages[hintCode]
		if !mapped && hintCode != HintCodeOutstandingTransaction && hintCode != HintCodeStarted {
			t.Errorf("pending hint code %s has no message", hintCode)
		}
	}
	for _, hintCode := range failed {
		if _, mapped := failedMessages[hintCode]; !mapped && hintCode != HintCodeStartFailed {
			t.Errorf("failed hint code %s has no message", hintCode)
		}
	}
}

func TestMessage(t *testing.T) {
	t.Parallel()

	for name, message := range userMessages {
		if message.Swedish == "" || message.English == "" {
			t.Errorf("%s lacks a text", name)
		}
		if got := Message(name); got == nil || got.Name != name {
			t.Errorf("Message(%s) = %+v", name, got)
		}
	}
	if got := Message("RFA7"); got != nil {
		t.Errorf("Message(RFA7) = %+v, want none: BankID gives no RFA7", got)
	}

	// A message handed out is a copy: changing it changes no other.
	first := Message(Rfa1)
	if first == nil {
		t.Fatal("Message(RFA1) = nil")
	}
	first.English = "changed"
	if second := Message(Rfa1); second == nil || second.English == "changed" {
		t.Error("changing a message changed the table")
	}
}

func TestUserMessageText(t *testing.T) {
	t.Parallel()

	message := Message(Rfa1)
	testCases := []struct {
		name     string
		language string
		want     string
	}{
		{name: "swedish", language: "sv", want: "Starta BankID-appen."},
		{name: "swedish in sweden", language: "sv-SE", want: "Starta BankID-appen."},
		{name: "swedish in capitals", language: "SV", want: "Starta BankID-appen."},
		{name: "english", language: "en", want: "Start your BankID app."},
		{name: "a language without texts", language: "fi", want: "Start your BankID app."},
		{name: "no language", want: "Start your BankID app."},
		{name: "a language merely starting with sv", language: "svx", want: "Start your BankID app."},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := message.Text(testCase.language); got != testCase.want {
				t.Errorf("%s: Text(%q) = %q, want %q", testCase.name, testCase.language, got, testCase.want)
			}
		})
	}

	var none *UserMessage
	if got := none.Text("sv"); got != "" {
		t.Errorf("Text() of no message = %q", got)
	}
}

func TestErrorMessage(t *testing.T) {
	t.Parallel()

	refusal := func(code string) error {
		return fmt.Errorf("sign: %w", &Error{StatusCode: 400, ErrorCode: code})
	}

	testCases := []struct {
		name string
		err  error
		want MessageName
	}{
		{name: "no error"},
		{name: "already in progress", err: refusal(ErrorCodeAlreadyInProgress), want: Rfa4},
		{name: "internal error", err: refusal(ErrorCodeInternalError), want: Rfa5},
		{name: "request timeout", err: refusal(ErrorCodeRequestTimeout), want: Rfa5},
		{name: "maintenance", err: refusal(ErrorCodeMaintenance), want: Rfa5},
		{name: "the relying party's error", err: refusal(ErrorCodeInvalidParameters), want: Rfa22},
		{name: "a code added since", err: refusal("somethingNew"), want: Rfa22},
		{name: "no answer", err: fmt.Errorf("collect: %w", errNoAnswer), want: Rfa5},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := ErrorMessage(testCase.err)
			if testCase.want == "" {
				if got != nil {
					t.Errorf("%s: ErrorMessage() = %s, want none", testCase.name, got.Name)
				}
				return
			}
			if got == nil || got.Name != testCase.want {
				t.Errorf("%s: ErrorMessage() = %+v, want %s", testCase.name, got, testCase.want)
			}
		})
	}
}
