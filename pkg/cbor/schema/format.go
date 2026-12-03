package schema

import (
	"errors"
	"fmt"
	"net/mail"
)

// FormatValidator validates a text value against a named format.
type FormatValidator func(value string) error

// ErrNotBareAddress reports an email value with anything besides the address
// itself, e.g. a display name ("Name <user@example.com>").
var ErrNotBareAddress = errors.New("not a bare address")

// ErrNotUuid reports a value that is not a UUID in its textual form: 32 hexadecimal digits in
// groups of 8, 4, 4, 4 and 12, joined by hyphens.
var ErrNotUuid = errors.New("not a uuid")

var formatRegistry = map[string]FormatValidator{
	"email": validateEmail,
	"uuid":  validateUuid,
}

// RegisterFormat makes a format validator available to schemas referencing it by name.
func RegisterFormat(name string, formatValidator FormatValidator) {
	formatRegistry[name] = formatValidator
}

func validateEmail(value string) error {
	address, err := mail.ParseAddress(value)
	if err != nil {
		return fmt.Errorf("parse address: %w", err)
	}

	// Reject forms with a display name ("Name <user@example.com>").
	if address.Address != value {
		return ErrNotBareAddress
	}

	return nil
}

// validateUuid accepts what the JSON schema's uuid format accepts, so that a field described once
// is held to the same form whichever codec carries it: the textual form, in either case.
func validateUuid(value string) error {
	if len(value) != 36 {
		return ErrNotUuid
	}

	for i := range len(value) {
		character := value[i]
		switch i {
		case 8, 13, 18, 23:
			if character != '-' {
				return ErrNotUuid
			}
		default:
			if !isHexDigit(character) {
				return ErrNotUuid
			}
		}
	}

	return nil
}

func isHexDigit(character byte) bool {
	return (character >= '0' && character <= '9') ||
		(character >= 'a' && character <= 'f') ||
		(character >= 'A' && character <= 'F')
}
