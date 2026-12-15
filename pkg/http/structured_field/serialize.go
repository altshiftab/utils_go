package structured_field

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
)

// The bounds of what can be written: an integer of fifteen digits, and a decimal of twelve digits
// before the point.
const (
	maxInteger            = 999_999_999_999_999
	maxDecimalThousandths = 1_000_000_000_000_000
	decimalScale          = 1000
)

// What a value cannot be written for, each wrapped in altshiftErrors.ErrValidationError.
var (
	ErrBadKey            = errors.New("not a key")
	ErrBadToken          = errors.New("not a token")
	ErrBadString         = errors.New("string is not printable ascii")
	ErrNumberOutOfRange  = errors.New("number out of range")
	ErrUnsupportedType   = errors.New("unsupported bare item type")
	ErrBadDisplayString  = errors.New("display string is not utf-8")
	errUnsupportedMember = errors.New("unsupported member type")
)

const hexadecimalDigits = "0123456789abcdef"

// ErrDuplicateKey is returned for parameters, or a dictionary, with a key given twice: a recipient
// would keep the last of the two, which is not what was written.
var ErrDuplicateKey = errors.New("duplicate key")

func invalid(reason error, value any) error {
	return fmt.Errorf("%w: %w: %v", altshiftErrors.ErrValidationError, reason, value)
}

func writeKey(builder *strings.Builder, key string) error {
	if !IsKey(key) {
		return invalid(ErrBadKey, strconv.Quote(key))
	}
	builder.WriteString(key)

	return nil
}

// writeDecimal writes a decimal with at most three fractional digits, rounding what is beyond them
// to the nearest even digit. It rounds the digits the number is written with, not the binary value
// behind them: 0.5015 is a tie and becomes 0.502, though the float64 nearest to it lies just below.
func writeDecimal(builder *strings.Builder, decimal Decimal) error {
	value := float64(decimal)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return invalid(ErrNumberOutOfRange, value)
	}

	integral, fractional, _ := strings.Cut(strconv.FormatFloat(math.Abs(value), 'f', -1, 64), ".")
	if len(integral) > maxDecimalIntegralDigits {
		return invalid(ErrNumberOutOfRange, value)
	}

	kept, rest := fractional, ""
	if len(fractional) > maxDecimalFractionalDigits {
		kept, rest = fractional[:maxDecimalFractionalDigits], fractional[maxDecimalFractionalDigits:]
	}
	kept += strings.Repeat("0", maxDecimalFractionalDigits-len(kept))

	// The integral digits and the three kept ones, as a count of thousandths.
	thousandths, err := strconv.ParseInt(integral+kept, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: strconv parse int: %w", altshiftErrors.ErrValidationError, err)
	}

	if rest != "" {
		isTie := rest[0] == '5' && strings.Trim(rest[1:], "0") == ""
		if (isTie && thousandths%2 == 1) || (!isTie && rest[0] >= '5') {
			thousandths++
		}
	}

	if thousandths >= maxDecimalThousandths {
		return invalid(ErrNumberOutOfRange, value)
	}

	if value < 0 && thousandths != 0 {
		builder.WriteByte('-')
	}
	builder.WriteString(strconv.FormatInt(thousandths/decimalScale, 10))
	builder.WriteByte('.')

	// A decimal keeps its point and one digit after it, which is what tells it from an integer.
	fraction := strings.TrimRight(fmt.Sprintf("%03d", thousandths%decimalScale), "0")
	if fraction == "" {
		fraction = "0"
	}
	builder.WriteString(fraction)

	return nil
}

func writeString(builder *strings.Builder, value string) error {
	if !IsString(value) {
		return invalid(ErrBadString, strconv.Quote(value))
	}

	builder.WriteByte('"')
	for index := range len(value) {
		c := value[index]
		if c == '"' || c == '\\' {
			builder.WriteByte('\\')
		}
		builder.WriteByte(c)
	}
	builder.WriteByte('"')

	return nil
}

func writeDisplayString(builder *strings.Builder, value DisplayString) error {
	if !utf8.ValidString(string(value)) {
		return invalid(ErrBadDisplayString, strconv.Quote(string(value)))
	}

	builder.WriteString(`%"`)
	for index := range len(value) {
		c := value[index]
		if c == '%' || c == '"' || !isPrintable(c) {
			builder.WriteByte('%')
			builder.WriteByte(hexadecimalDigits[c>>4])
			builder.WriteByte(hexadecimalDigits[c&0x0f])
		} else {
			builder.WriteByte(c)
		}
	}
	builder.WriteByte('"')

	return nil
}

func writeInteger(builder *strings.Builder, integer int64) error {
	if integer < -maxInteger || integer > maxInteger {
		return invalid(ErrNumberOutOfRange, integer)
	}
	builder.WriteString(strconv.FormatInt(integer, 10))

	return nil
}

func writeBareItem(builder *strings.Builder, value any) error {
	switch typedValue := value.(type) {
	case int64:
		return writeInteger(builder, typedValue)
	case int:
		return writeInteger(builder, int64(typedValue))
	case Decimal:
		return writeDecimal(builder, typedValue)
	case string:
		return writeString(builder, typedValue)
	case Token:
		if !IsToken(string(typedValue)) {
			return invalid(ErrBadToken, strconv.Quote(string(typedValue)))
		}
		builder.WriteString(string(typedValue))
	case []byte:
		builder.WriteByte(':')
		builder.WriteString(base64.StdEncoding.EncodeToString(typedValue))
		builder.WriteByte(':')
	case bool:
		if typedValue {
			builder.WriteString("?1")
		} else {
			builder.WriteString("?0")
		}
	case Date:
		builder.WriteByte('@')
		return writeInteger(builder, int64(typedValue))
	case DisplayString:
		return writeDisplayString(builder, typedValue)
	default:
		return invalid(ErrUnsupportedType, fmt.Sprintf("%T", value))
	}

	return nil
}

func writeParameters(builder *strings.Builder, parameters Parameters) error {
	for index, parameter := range parameters {
		if parameter == nil {
			return nil_error.New("parameter")
		}
		for _, earlier := range parameters[:index] {
			if earlier != nil && earlier.Key == parameter.Key {
				return invalid(ErrDuplicateKey, strconv.Quote(parameter.Key))
			}
		}

		builder.WriteByte(';')
		if err := writeKey(builder, parameter.Key); err != nil {
			return err
		}

		// A parameter that is true is written as its key alone.
		if value, ok := parameter.Value.(bool); ok && value {
			continue
		}

		builder.WriteByte('=')
		if err := writeBareItem(builder, parameter.Value); err != nil {
			return err
		}
	}

	return nil
}

func writeItem(builder *strings.Builder, item *Item) error {
	if item == nil {
		return nil_error.New("item")
	}

	if err := writeBareItem(builder, item.Value); err != nil {
		return err
	}

	return writeParameters(builder, item.Parameters)
}

func writeInnerList(builder *strings.Builder, innerList *InnerList) error {
	if innerList == nil {
		return nil_error.New("inner list")
	}

	builder.WriteByte('(')
	for index, item := range innerList.Items {
		if index > 0 {
			builder.WriteByte(' ')
		}
		if err := writeItem(builder, item); err != nil {
			return err
		}
	}
	builder.WriteByte(')')

	return writeParameters(builder, innerList.Parameters)
}

func writeMember(builder *strings.Builder, member Member) error {
	switch typedMember := member.(type) {
	case *Item:
		return writeItem(builder, typedMember)
	case *InnerList:
		return writeInnerList(builder, typedMember)
	case nil:
		return nil_error.New("member")
	}

	return invalid(errUnsupportedMember, fmt.Sprintf("%T", member))
}

// serialize runs a writer and hands back what it wrote, or why it could not, with a trace.
func serialize[T any](value T, write func(*strings.Builder, T) error) (string, error) {
	var builder strings.Builder
	if err := write(&builder, value); err != nil {
		return "", altshiftErrors.NewWithTrace(err, value)
	}

	return builder.String(), nil
}

// SerializeList writes a list as a field value. An empty list is the empty string, which is not
// sent as a header at all.
func SerializeList(list List) (string, error) {
	return serialize(list, func(builder *strings.Builder, list List) error {
		for index, member := range list {
			if index > 0 {
				builder.WriteString(", ")
			}
			if err := writeMember(builder, member); err != nil {
				return err
			}
		}

		return nil
	})
}

// SerializeDictionary writes a dictionary as a field value. An empty dictionary is the empty
// string, which is not sent as a header at all.
func SerializeDictionary(dictionary Dictionary) (string, error) {
	return serialize(dictionary, func(builder *strings.Builder, dictionary Dictionary) error {
		keys := make(map[string]struct{}, len(dictionary))

		for index, member := range dictionary {
			if member == nil {
				return nil_error.New("dictionary member")
			}
			if _, ok := keys[member.Key]; ok {
				return invalid(ErrDuplicateKey, strconv.Quote(member.Key))
			}
			keys[member.Key] = struct{}{}

			if index > 0 {
				builder.WriteString(", ")
			}
			if err := writeKey(builder, member.Key); err != nil {
				return err
			}

			// A member that is true is written as its key alone, with the parameters it has.
			if item, ok := member.Value.(*Item); ok && item != nil {
				if value, ok := item.Value.(bool); ok && value {
					if err := writeParameters(builder, item.Parameters); err != nil {
						return err
					}

					continue
				}
			}

			builder.WriteByte('=')
			if err := writeMember(builder, member.Value); err != nil {
				return err
			}
		}

		return nil
	})
}

// SerializeItem writes an item as a field value.
func SerializeItem(item *Item) (string, error) {
	return serialize(item, writeItem)
}
