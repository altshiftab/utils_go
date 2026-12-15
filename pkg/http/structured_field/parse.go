package structured_field

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

// The most digits a number may be written with: an integer has up to fifteen, and a decimal up to
// twelve before the point and three after it.
const (
	maxIntegerDigits           = 15
	maxDecimalIntegralDigits   = 12
	maxDecimalFractionalDigits = 3
	maxDecimalCharacters       = maxDecimalIntegralDigits + 1 + maxDecimalFractionalDigits
	hexadecimalDigitsPerByte   = 2
)

// What a value is refused for, each wrapped in altshiftErrors.ErrSyntaxError along with where in
// the value it was found.
var (
	ErrUnexpectedEnd       = errors.New("unexpected end of input")
	ErrUnexpectedCharacter = errors.New("unexpected character")
	ErrTrailingComma       = errors.New("trailing comma")
	ErrNumberTooLong       = errors.New("number has too many digits")
	ErrBadEscape           = errors.New("bad escape")
	ErrBadByteSequence     = errors.New("bad byte sequence")
	ErrBadUtf8             = errors.New("display string is not utf-8")
)

// parser walks a field value from its first byte to its last, as the algorithms of RFC 9651
// section 4.2 consume their input.
type parser struct {
	data     []byte
	position int
}

func (p *parser) isEmpty() bool {
	return p.position >= len(p.data)
}

// peek returns the next byte without consuming it, and false at the end of the input.
func (p *parser) peek() (byte, bool) {
	if p.isEmpty() {
		return 0, false
	}

	return p.data[p.position], true
}

// consume takes the next byte if it is the given one, and says whether it was.
func (p *parser) consume(expected byte) bool {
	if c, ok := p.peek(); ok && c == expected {
		p.position++
		return true
	}

	return false
}

func (p *parser) fail(reason error) error {
	return fmt.Errorf("%w: %w at offset %d", altshiftErrors.ErrSyntaxError, reason, p.position)
}

// failHere is the error for the byte the parser stands at not being what it has to be, which at
// the end of the input is that there is none.
func (p *parser) failHere() error {
	if p.isEmpty() {
		return p.fail(ErrUnexpectedEnd)
	}

	return p.fail(ErrUnexpectedCharacter)
}

func (p *parser) discardSpaces() {
	for p.consume(' ') {
	}
}

// discardOptionalWhitespace skips the spaces and tabs allowed around the comma between members.
func (p *parser) discardOptionalWhitespace() {
	for p.consume(' ') || p.consume('\t') {
	}
}

// parseMemberSeparator consumes what follows a member of a list or dictionary, and says whether
// another member follows.
func (p *parser) parseMemberSeparator() (bool, error) {
	p.discardOptionalWhitespace()
	if p.isEmpty() {
		return false, nil
	}

	if !p.consume(',') {
		return false, p.failHere()
	}

	p.discardOptionalWhitespace()
	if p.isEmpty() {
		return false, p.fail(ErrTrailingComma)
	}

	return true, nil
}

func (p *parser) parseList() (List, error) {
	var list List

	for !p.isEmpty() {
		member, err := p.parseItemOrInnerList()
		if err != nil {
			return nil, err
		}
		list = append(list, member)

		more, err := p.parseMemberSeparator()
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}

	return list, nil
}

func (p *parser) parseDictionary() (Dictionary, error) {
	var dictionary Dictionary
	memberByKey := make(map[string]*DictionaryMember)

	for !p.isEmpty() {
		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}

		var value Member
		if p.consume('=') {
			value, err = p.parseItemOrInnerList()
			if err != nil {
				return nil, err
			}
		} else {
			parameters, err := p.parseParameters()
			if err != nil {
				return nil, err
			}
			value = &Item{Value: true, Parameters: parameters}
		}

		// A key given again replaces what it mapped to, where it first stood.
		if member, ok := memberByKey[key]; ok && member != nil {
			member.Value = value
		} else {
			member = &DictionaryMember{Key: key, Value: value}
			memberByKey[key] = member
			dictionary = append(dictionary, member)
		}

		more, err := p.parseMemberSeparator()
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}

	return dictionary, nil
}

func (p *parser) parseItemOrInnerList() (Member, error) {
	if c, ok := p.peek(); ok && c == '(' {
		return p.parseInnerList()
	}

	return p.parseItem()
}

func (p *parser) parseInnerList() (*InnerList, error) {
	if !p.consume('(') {
		return nil, p.failHere()
	}

	innerList := &InnerList{}

	for !p.isEmpty() {
		p.discardSpaces()

		if p.consume(')') {
			parameters, err := p.parseParameters()
			if err != nil {
				return nil, err
			}
			innerList.Parameters = parameters

			return innerList, nil
		}

		item, err := p.parseItem()
		if err != nil {
			return nil, err
		}
		innerList.Items = append(innerList.Items, item)

		if c, ok := p.peek(); !ok || (c != ' ' && c != ')') {
			return nil, p.failHere()
		}
	}

	return nil, p.fail(ErrUnexpectedEnd)
}

func (p *parser) parseItem() (*Item, error) {
	value, err := p.parseBareItem()
	if err != nil {
		return nil, err
	}

	parameters, err := p.parseParameters()
	if err != nil {
		return nil, err
	}

	return &Item{Value: value, Parameters: parameters}, nil
}

func (p *parser) parseParameters() (Parameters, error) {
	var parameters Parameters
	var parameterByKey map[string]*Parameter

	for p.consume(';') {
		p.discardSpaces()

		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}

		var value any = true
		if p.consume('=') {
			value, err = p.parseBareItem()
			if err != nil {
				return nil, err
			}
		}

		if parameterByKey == nil {
			parameterByKey = make(map[string]*Parameter)
		}

		// A key given again replaces the value, where it first stood.
		if parameter, ok := parameterByKey[key]; ok && parameter != nil {
			parameter.Value = value
		} else {
			parameter = &Parameter{Key: key, Value: value}
			parameterByKey[key] = parameter
			parameters = append(parameters, parameter)
		}
	}

	return parameters, nil
}

func (p *parser) parseKey() (string, error) {
	start := p.position

	if c, ok := p.peek(); !ok || !isKeyStart(c) {
		return "", p.failHere()
	}

	for {
		c, ok := p.peek()
		if !ok || !isKeyCharacter(c) {
			break
		}
		p.position++
	}

	return string(p.data[start:p.position]), nil
}

func (p *parser) parseBareItem() (any, error) {
	c, ok := p.peek()
	if !ok {
		return nil, p.fail(ErrUnexpectedEnd)
	}

	switch {
	case c == '-' || isDigit(c):
		return p.parseNumber()
	case c == '"':
		return p.parseString()
	case isTokenStart(c):
		return p.parseToken(), nil
	case c == ':':
		return p.parseByteSequence()
	case c == '?':
		return p.parseBoolean()
	case c == '@':
		return p.parseDate()
	case c == '%':
		return p.parseDisplayString()
	}

	return nil, p.fail(ErrUnexpectedCharacter)
}

// parseNumber reads an integer, returned as an int64, or a decimal, returned as a Decimal.
func (p *parser) parseNumber() (any, error) {
	start := p.position
	p.consume('-')
	digitsStart := p.position

	if c, ok := p.peek(); !ok || !isDigit(c) {
		return nil, p.failHere()
	}

	pointPosition := -1

	for {
		c, ok := p.peek()
		if !ok {
			break
		}

		if c == '.' && pointPosition == -1 {
			if p.position-digitsStart > maxDecimalIntegralDigits {
				return nil, p.fail(ErrNumberTooLong)
			}
			pointPosition = p.position
		} else if !isDigit(c) {
			break
		}
		p.position++

		length := p.position - digitsStart
		if (pointPosition == -1 && length > maxIntegerDigits) || length > maxDecimalCharacters {
			return nil, p.fail(ErrNumberTooLong)
		}
	}

	text := string(p.data[start:p.position])

	if pointPosition == -1 {
		integer, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: strconv parse int: %w", altshiftErrors.ErrSyntaxError, err)
		}

		return integer, nil
	}

	fractionalDigits := p.position - pointPosition - 1
	if fractionalDigits == 0 {
		return nil, p.failHere()
	}
	if fractionalDigits > maxDecimalFractionalDigits {
		return nil, p.fail(ErrNumberTooLong)
	}

	decimal, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: strconv parse float: %w", altshiftErrors.ErrSyntaxError, err)
	}

	return Decimal(decimal), nil
}

func (p *parser) parseString() (string, error) {
	if !p.consume('"') {
		return "", p.failHere()
	}

	var builder strings.Builder

	for !p.isEmpty() {
		c := p.data[p.position]

		switch {
		case c == '\\':
			p.position++

			escaped, ok := p.peek()
			if !ok {
				return "", p.fail(ErrUnexpectedEnd)
			}
			if escaped != '"' && escaped != '\\' {
				return "", p.fail(ErrBadEscape)
			}
			builder.WriteByte(escaped)
		case c == '"':
			p.position++
			return builder.String(), nil
		case !isPrintable(c):
			return "", p.fail(ErrUnexpectedCharacter)
		default:
			builder.WriteByte(c)
		}

		p.position++
	}

	return "", p.fail(ErrUnexpectedEnd)
}

// parseToken reads a token, which the caller has seen the first character of.
func (p *parser) parseToken() Token {
	start := p.position
	p.position++

	for {
		c, ok := p.peek()
		if !ok || !isTokenCharacter(c) {
			break
		}
		p.position++
	}

	return Token(p.data[start:p.position])
}

func (p *parser) parseByteSequence() ([]byte, error) {
	if !p.consume(':') {
		return nil, p.failHere()
	}

	start := p.position

	for {
		c, ok := p.peek()
		if !ok {
			return nil, p.fail(ErrUnexpectedEnd)
		}
		if c == ':' {
			break
		}
		if !isAlpha(c) && !isDigit(c) && c != '+' && c != '/' && c != '=' {
			return nil, p.fail(ErrUnexpectedCharacter)
		}
		p.position++
	}

	// A sender pads; a recipient takes what is not padded too, and whatever the unused bits of the
	// last character are. Padding that is there has to be the padding the length calls for: none
	// but padding, or more of it than that, is not base64.
	encoded := string(p.data[start:p.position])
	encoding := base64.RawStdEncoding
	if strings.Contains(encoded, "=") {
		encoding = base64.StdEncoding
	}

	decoded, err := encoding.DecodeString(encoded)
	if err != nil {
		p.position = start
		return nil, p.fail(fmt.Errorf("%w: %w", ErrBadByteSequence, err))
	}
	p.position++

	// A byte sequence is never nil, so that an empty one is told from there being none.
	if decoded == nil {
		decoded = []byte{}
	}

	return decoded, nil
}

func (p *parser) parseBoolean() (bool, error) {
	if !p.consume('?') {
		return false, p.failHere()
	}

	if p.consume('1') {
		return true, nil
	}
	if p.consume('0') {
		return false, nil
	}

	return false, p.failHere()
}

func (p *parser) parseDate() (Date, error) {
	if !p.consume('@') {
		return 0, p.failHere()
	}

	start := p.position

	number, err := p.parseNumber()
	if err != nil {
		return 0, err
	}

	seconds, ok := number.(int64)
	if !ok {
		p.position = start
		return 0, p.fail(ErrUnexpectedCharacter)
	}

	return Date(seconds), nil
}

// hexadecimalValue is the value of a lowercase hexadecimal digit, the only kind a display string's
// escapes are written with.
func hexadecimalValue(c byte) (byte, bool) {
	switch {
	case isDigit(c):
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}

	return 0, false
}

func (p *parser) parseDisplayString() (DisplayString, error) {
	if !p.consume('%') {
		return "", p.failHere()
	}
	if !p.consume('"') {
		return "", p.failHere()
	}

	start := p.position

	var decoded []byte

	for !p.isEmpty() {
		c := p.data[p.position]

		switch {
		case !isPrintable(c):
			return "", p.fail(ErrUnexpectedCharacter)
		case c == '%':
			if p.position+hexadecimalDigitsPerByte >= len(p.data) {
				p.position = len(p.data)
				return "", p.fail(ErrUnexpectedEnd)
			}

			high, highOk := hexadecimalValue(p.data[p.position+1])
			low, lowOk := hexadecimalValue(p.data[p.position+2])
			if !highOk || !lowOk {
				return "", p.fail(ErrBadEscape)
			}

			decoded = append(decoded, high<<4|low)
			p.position += hexadecimalDigitsPerByte
		case c == '"':
			if !utf8.Valid(decoded) {
				p.position = start
				return "", p.fail(ErrBadUtf8)
			}
			p.position++

			return DisplayString(decoded), nil
		default:
			decoded = append(decoded, c)
		}

		p.position++
	}

	return "", p.fail(ErrUnexpectedEnd)
}

// parse runs one of the three top-level parsers over the whole of a field value: between the
// spaces that may surround it, and with nothing left over.
func parse[T any](data []byte, parseValue func(*parser) (T, error)) (T, error) {
	var zero T

	p := &parser{data: data}
	p.discardSpaces()

	value, err := parseValue(p)
	if err != nil {
		return zero, altshiftErrors.NewWithTrace(err, data)
	}

	p.discardSpaces()
	if !p.isEmpty() {
		return zero, altshiftErrors.NewWithTrace(p.fail(ErrUnexpectedCharacter), data)
	}

	return value, nil
}

// ParseList reads a field value defined as a list. A header given on several lines is one list:
// join the lines with a comma before parsing them. An empty value is an empty list.
func ParseList(data []byte) (List, error) {
	return parse(data, (*parser).parseList)
}

// ParseDictionary reads a field value defined as a dictionary. As with a list, several header
// lines are joined with a comma first, and an empty value is an empty dictionary.
func ParseDictionary(data []byte) (Dictionary, error) {
	return parse(data, (*parser).parseDictionary)
}

// ParseItem reads a field value defined as a single item.
func ParseItem(data []byte) (*Item, error) {
	return parse(data, (*parser).parseItem)
}
