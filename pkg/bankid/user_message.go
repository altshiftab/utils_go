package bankid

import (
	"errors"
	"strings"
)

// MessageName is the short name BankID gives one of the user messages it recommends, such as RFA1.
// A message with variants for where BankID is used has a letter after the number: RFA15A on a
// computer, RFA15B on a phone or tablet.
type MessageName string

// The recommended user messages.
const (
	Rfa1   MessageName = "RFA1"
	Rfa2   MessageName = "RFA2"
	Rfa3   MessageName = "RFA3"
	Rfa4   MessageName = "RFA4"
	Rfa5   MessageName = "RFA5"
	Rfa6   MessageName = "RFA6"
	Rfa8   MessageName = "RFA8"
	Rfa9   MessageName = "RFA9"
	Rfa13  MessageName = "RFA13"
	Rfa15A MessageName = "RFA15A"
	Rfa15B MessageName = "RFA15B"
	Rfa16  MessageName = "RFA16"
	Rfa17A MessageName = "RFA17A"
	Rfa17B MessageName = "RFA17B"
	Rfa19  MessageName = "RFA19"
	Rfa20  MessageName = "RFA20"
	Rfa21  MessageName = "RFA21"
	Rfa22  MessageName = "RFA22"
	Rfa23  MessageName = "RFA23"
	Rfa24  MessageName = "RFA24"
	Rfa25  MessageName = "RFA25"
	Rfa26  MessageName = "RFA26"
	Rfa27  MessageName = "RFA27"
	Rfa28  MessageName = "RFA28"
	Rfa29  MessageName = "RFA29"
	Rfa30  MessageName = "RFA30"
)

// UserMessage is a message BankID recommends showing the user, in Swedish and English.
type UserMessage struct {
	Name    MessageName
	Swedish string
	English string
}

// Text is the message in language, a BCP 47 tag: Swedish for "sv" and its regional forms, English
// for any other.
func (m *UserMessage) Text(language string) string {
	if m == nil {
		return ""
	}
	language = strings.ToLower(language)
	if language == "sv" || strings.HasPrefix(language, "sv-") {
		return m.Swedish
	}
	return m.English
}

// userMessages are the texts of https://developers.bankid.com/ui-resources/user-messages, read
// 2026-12-21, with two slips of the page put right: "gitligt" in RFA15B's Swedish, and "you ID
// document" in RFA23's English.
var userMessages = map[MessageName]UserMessage{
	Rfa1: {
		Swedish: "Starta BankID-appen.",
		English: "Start your BankID app.",
	},
	Rfa2: {
		Swedish: "Du verkar inte ha BankID-appen. Installera den och skaffa ett BankID.",
		English: "You don't seem to have the BankID app. Install the app and get a BankID.",
	},
	Rfa3: {
		Swedish: "Åtgärden avbröts. Försök igen.",
		English: "The action was cancelled. Please try again.",
	},
	Rfa4: {
		Swedish: "En identifiering eller underskrift pågår redan för ditt personnummer. Försök igen.",
		English: "An identification or signature is already in progress for your personal identity number. Please try again.",
	},
	Rfa5: {
		Swedish: "Något gick fel. Försök igen.",
		English: "Something went wrong. Please try again.",
	},
	Rfa6: {
		Swedish: "Åtgärden avbröts.",
		English: "The action was cancelled.",
	},
	Rfa8: {
		Swedish: "BankID-appen svarar inte. Kontrollera att den är startad och att du har internetanslutning. Försök sedan igen.",
		English: "The BankID app is not responding. Please check that it’s started and that you have internet access. Try again.",
	},
	Rfa9: {
		Swedish: "Skriv in din säkerhetskod i BankID-appen och välj Identifiera eller Skriv under.",
		English: "Enter your security code in the BankID app and select Identify or Sign.",
	},
	Rfa13: {
		Swedish: "Försöker starta BankID-appen.",
		English: "Trying to start your BankID app.",
	},
	Rfa15A: {
		Swedish: "Söker efter BankID. Säkerställ att du har ett giltigt BankID på den här datorn. Om du har ett BankID på kort, sätt in kortet i kortläsaren.",
		English: "Searching for BankID. Make sure you have a valid BankID on this computer. If you have a BankID on card, please insert the card into your card reader.",
	},
	Rfa15B: {
		Swedish: "Söker efter BankID. Säkerställ att du har ett giltigt BankID på den här enheten.",
		English: "Searching for BankID. Make sure you have a valid BankID on this device.",
	},
	Rfa16: {
		Swedish: "Ditt BankID är för gammalt eller spärrat. Använd ett annat BankID eller skaffa ett nytt hos din bank.",
		English: "Your BankID is blocked or too old. Please use another BankID or get a new one from your bank.",
	},
	Rfa17A: {
		Swedish: "Du verkar inte ha BankID-appen/programmet. Installera den och skaffa ett BankID hos din bank.",
		English: "You don't seem to have the BankID app/program. Please install it and get a BankID from your bank.",
	},
	Rfa17B: {
		Swedish: "Misslyckades att läsa av QR-koden. Starta BankID-appen och läs av QR-koden.",
		English: "Failed to scan the QR code. Start the BankID app and scan the QR code.",
	},
	Rfa19: {
		Swedish: "Vill du använda BankID på den här datorn eller ett Mobilt BankID?",
		English: "Would you like to use BankID on this computer, or a Mobile BankID?",
	},
	Rfa20: {
		Swedish: "Vill du använda BankID på den här enheten eller på en annan enhet?",
		English: "Do you want to use BankID on this device or another device?",
	},
	Rfa21: {
		Swedish: "En identifiering eller underskrift pågår.",
		English: "An identification or signing is in progress.",
	},
	Rfa22: {
		Swedish: "Något gick fel. Försök igen.",
		English: "Something went wrong. Please try again.",
	},
	Rfa23: {
		Swedish: "Fotografera och läs av din ID-handling med BankID-appen.",
		English: "Take a photo of, and scan, your ID document with the BankID app.",
	},
	Rfa24: {
		Swedish: "Gör en ansiktsigenkänning i BankID-appen.",
		English: "Perform facial recognition in your BankID app.",
	},
	Rfa25: {
		Swedish: "Välj hur du vill bekräfta din identitet i BankID-appen.",
		English: "Select how to confirm your identity in your BankID app.",
	},
	Rfa26: {
		Swedish: "Kontrollen av din ID-handling misslyckades. Försök igen.",
		English: "The verification of your ID document failed. Please try again.",
	},
	Rfa27: {
		Swedish: "Ansiktsigenkänningen misslyckades. Försök igen.",
		English: "The facial recognition failed. Please try again.",
	},
	Rfa28: {
		Swedish: "Din enhet saknar den läsare som behövs för att kontrollera ID-handlingar.",
		English: "Your device doesn’t have the reader needed to verify ID documents.",
	},
	Rfa29: {
		Swedish: "Du har flera BankID på din enhet. Du behöver radera alla utom ett BankID för att kunna slutföra identifieringen. Det gör du under Meny - Inställningar i din BankID-app.",
		English: "You have several BankID on your device. You need to delete all but one BankID to be able to complete the identification. This is done under Menu - Settings in your BankID app.",
	},
	Rfa30: {
		Swedish: "Bekräftelsen av din identitet misslyckades. Försök igen.",
		English: "The verification of your identity failed. Please try again.",
	},
}

// Message returns the recommended user message of the name, or nil for a name BankID does not give.
func Message(name MessageName) *UserMessage {
	message, ok := userMessages[name]
	if !ok {
		return nil
	}
	message.Name = name
	return &message
}

// Launch is how the user was sent to their BankID, which some of the messages depend on.
type Launch int

const (
	// LaunchQrCode is a QR code shown for the app on another device to read.
	LaunchQrCode Launch = iota
	// LaunchAutoStartMobile is the app opened with the autostart token on the phone or tablet the
	// order was started on.
	LaunchAutoStartMobile
	// LaunchAutoStartComputer is BankID opened with the autostart token on the computer the order was
	// started on, where the BankID may be a file or on a card.
	LaunchAutoStartComputer
)

func (l Launch) autoStarted() bool {
	return l == LaunchAutoStartMobile || l == LaunchAutoStartComputer
}

// pendingMessages and failedMessages are the hint codes' messages that do not depend on the launch.
var (
	pendingMessages = map[HintCode]MessageName{
		HintCodeNoClient:   Rfa1,
		HintCodeUserMrtd:   Rfa23,
		HintCodeUserSign:   Rfa9,
		HintCodeProcessing: Rfa21,
		HintCodeUserStepUp: Rfa25,
		HintCodeUserFace:   Rfa24,
		// BankID names no message for a user asked to confirm a call; the general one fits.
		HintCodeUserCallConfirm: Rfa21,
	}
	failedMessages = map[HintCode]MessageName{
		HintCodeExpiredTransaction:      Rfa8,
		HintCodeCertificateErr:          Rfa16,
		HintCodeUserCancel:              Rfa6,
		HintCodeCancelled:               Rfa3,
		HintCodeMrtdVerificationFailed:  Rfa26,
		HintCodeFacialRecognitionFailed: Rfa27,
		HintCodeNfcNotSupportedByDevice: Rfa28,
		HintCodeMultipleBankIdsOnDevice: Rfa29,
		HintCodeStepUpFailed:            Rfa30,
		// BankID names no message for a user who said they are not in the call; it is their own
		// cancellation.
		HintCodeUserDeclinedCall: Rfa6,
		// Nor for an app too old for what the order asked, for which BankID says to ask the user to
		// update it: no recommended message says so, so a relying party that asks for such features
		// says it in its own words, and this gives the general one.
		HintCodeNotSupportedByUserApp: Rfa22,
	}
)

// CollectMessage returns the message BankID recommends for where a collected order stands, launched
// as launch: nil for a completed order, which the relying party answers in its own words, and the
// general message for a hint code BankID added since.
func CollectMessage(response *CollectResponse, launch Launch) *UserMessage {
	if response == nil {
		return nil
	}

	switch response.Status {
	case StatusComplete:
		return nil
	case StatusPending:
		if response.HintCode == HintCodeOutstandingTransaction {
			if launch.autoStarted() {
				return Message(Rfa13)
			}
			return Message(Rfa1)
		}
		if response.HintCode == HintCodeStarted {
			if launch == LaunchAutoStartComputer {
				return Message(Rfa15A)
			}
			return Message(Rfa15B)
		}
		if name, ok := pendingMessages[response.HintCode]; ok {
			return Message(name)
		}
		return Message(Rfa21)
	default:
		if response.HintCode == HintCodeStartFailed {
			if launch.autoStarted() {
				return Message(Rfa17A)
			}
			return Message(Rfa17B)
		}
		if name, ok := failedMessages[response.HintCode]; ok {
			return Message(name)
		}
		return Message(Rfa22)
	}
}

// ErrorMessage returns the message BankID recommends for an order that could not be started,
// collected or cancelled: RFA4 for one already in progress for the personal number, RFA5 for BankID's
// own failure or a request that did not get through, and the general message for any other refusal,
// which is the relying party's error rather than one for the user to know of. nil for no error.
func ErrorMessage(err error) *UserMessage {
	if err == nil {
		return nil
	}

	refusal, ok := errors.AsType[*Error](err)
	if !ok {
		return Message(Rfa5)
	}
	switch refusal.ErrorCode {
	case ErrorCodeAlreadyInProgress:
		return Message(Rfa4)
	case ErrorCodeRequestTimeout, ErrorCodeInternalError, ErrorCodeMaintenance:
		return Message(Rfa5)
	default:
		return Message(Rfa22)
	}
}
