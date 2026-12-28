// Package dbus is a D-Bus client of a small size: method calls, and the signals waited for, over a Unix socket with
// EXTERNAL authentication. Values are marshalled by their signatures.
package dbus

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
)

var (
	// ErrMessage is a message that breaks the D-Bus wire format.
	ErrMessage = errors.New("not a D-Bus message")
	// ErrRefused is the bus, or a peer on it, refusing a call or this client.
	ErrRefused = errors.New("the bus refused")
)

// Error is an error reply to a call: its name, as org.freedesktop.DBus.Error.AccessDenied, and its text.
type Error struct {
	Name string
	Text string
}

func (replyError *Error) Error() string {
	if replyError.Text == "" {
		return replyError.Name
	}

	return replyError.Name + ": " + replyError.Text
}

// Unwrap makes an error reply ErrRefused.
func (replyError *Error) Unwrap() error {
	return ErrRefused
}

// The bus itself, as a peer on it.
const (
	BusName      = "org.freedesktop.DBus"
	BusPath      = "/org/freedesktop/DBus"
	BusInterface = "org.freedesktop.DBus"
)

// DefaultSystemBusSocket is the system bus's socket where DBUS_SYSTEM_BUS_ADDRESS names none.
const DefaultSystemBusSocket = "/run/dbus/system_bus_socket"

// Message types.
const (
	TypeMethodCall   byte = 1
	TypeMethodReturn byte = 2
	TypeError        byte = 3
	TypeSignal       byte = 4
)

// Header fields.
const (
	FieldPath        byte = 1
	FieldInterface   byte = 2
	FieldMember      byte = 3
	FieldErrorName   byte = 4
	FieldReplySerial byte = 5
	FieldDestination byte = 6
	FieldSender      byte = 7
	FieldSignature   byte = 8
	FieldUnixFds     byte = 9
)

// maxMessage is the longest message read: the specification's limit.
const maxMessage = 128 << 20

// maxDepth is how deeply types may nest: the specification's limit for arrays and structs together.
const maxDepth = 64

// maxArray is the longest array: the specification's limit.
const maxArray = 64 << 20

// maxKept is how many of the signals read during calls are kept for Wait: past it, the earliest are dropped.
const maxKept = 256

// basicTypes are the types a dict entry's key may be.
const basicTypes = "ybnqiuxtdsogh"

// ObjectPath is a value marshalled as an object path, o. One decodes as a string.
type ObjectPath string

// Variant is a value marshalled with its signature, v.
type Variant struct {
	Signature string
	Value     any
}

// splitSignature splits a signature into its complete types.
func splitSignature(signature string) ([]string, error) {
	var types []string
	for signature != "" {
		length, err := completeType(signature, 0)
		if err != nil {
			return nil, err
		}
		types = append(types, signature[:length])
		signature = signature[length:]
	}

	return types, nil
}

// completeType is the length of the complete type a signature starts with. A dict entry is one only as an array's
// element.
func completeType(signature string, depth int) (int, error) {
	if depth > maxDepth {
		return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: types nested too deeply", ErrMessage))
	}
	if signature == "" {
		return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a signature cut short", ErrMessage))
	}
	switch signature[0] {
	case 'y', 'b', 'n', 'q', 'i', 'u', 'x', 't', 'd', 's', 'o', 'g', 'v', 'h':
		return 1, nil
	case 'a':
		completeElement := completeType
		if len(signature) > 1 && signature[1] == '{' {
			completeElement = dictEntry
		}
		length, err := completeElement(signature[1:], depth+1)
		return 1 + length, err
	case '(':
		at := 1
		for at < len(signature) && signature[at] != ')' {
			length, err := completeType(signature[at:], depth+1)
			if err != nil {
				return 0, err
			}
			at += length
		}
		if at >= len(signature) || at == 1 {
			return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: an unclosed or empty struct in %q", ErrMessage, signature))
		}
		return at + 1, nil
	default:
		return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: type %q", ErrMessage, signature[0]))
	}
}

// dictEntry is the length of the dict entry a signature starts with: a basic type's key and one complete type's
// value, in braces.
func dictEntry(signature string, depth int) (int, error) {
	if depth > maxDepth {
		return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: types nested too deeply", ErrMessage))
	}
	if len(signature) < 4 || strings.IndexByte(basicTypes, signature[1]) < 0 {
		return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a dict entry without a basic key in %q", ErrMessage, signature))
	}
	length, err := completeType(signature[2:], depth+1)
	if err != nil {
		return 0, err
	}
	end := 2 + length
	if end >= len(signature) || signature[end] != '}' {
		return 0, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a dict entry not of one key and one value in %q", ErrMessage, signature))
	}

	return end + 1, nil
}

// alignment is the boundary a type's values start on.
func alignment(signature string) int {
	switch signature[0] {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 'x', 't', 'd', '(', '{':
		return 8
	default:
		return 4
	}
}

// encoder marshals values little-endian, aligned from the start of its data, which is where a message or its body
// starts: both start on an eight-byte boundary.
type encoder struct {
	data  []byte
	depth int
}

func (encoder *encoder) align(boundary int) {
	for len(encoder.data)%boundary != 0 {
		encoder.data = append(encoder.data, 0)
	}
}

func (encoder *encoder) uint32(value uint32) {
	encoder.align(4)
	encoder.data = binary.LittleEndian.AppendUint32(encoder.data, value)
}

func (encoder *encoder) string(value string) error {
	if strings.IndexByte(value, 0) >= 0 || uint64(len(value)) > math.MaxUint32 {
		return altshiftErrors.NewWithTrace(fmt.Errorf("%w: a string with a NUL or too long", ErrMessage))
	}
	encoder.uint32(uint32(len(value))) //nolint:gosec // checked above
	encoder.data = append(append(encoder.data, value...), 0)

	return nil
}

func (encoder *encoder) signature(value string) error {
	if len(value) > math.MaxUint8 {
		return altshiftErrors.NewWithTrace(fmt.Errorf("%w: a signature too long", ErrMessage))
	}
	if _, err := splitSignature(value); err != nil {
		return err
	}
	encoder.data = append(append(append(encoder.data, byte(len(value))), value...), 0) //nolint:gosec // checked above

	return nil
}

// encode marshals a value as the complete type signature: byte, bool, int16, uint16, int32, uint32, int64, uint64,
// float64, string, ObjectPath, *Variant, []any for an array, a struct or a dict entry, and []byte for an array of
// bytes as well. Values nest as deeply as a decoder takes them.
func (encoder *encoder) encode(signature string, value any) error {
	mismatch := func() error {
		return altshiftErrors.NewWithTrace(fmt.Errorf("%w: %T as %s", ErrMessage, value, signature))
	}
	encoder.depth++
	defer func() { encoder.depth-- }()
	if encoder.depth > maxDepth {
		return altshiftErrors.NewWithTrace(fmt.Errorf("%w: values nested too deeply", ErrMessage))
	}

	switch signature[0] {
	case 'y':
		number, ok := value.(byte)
		if !ok {
			return mismatch()
		}
		encoder.data = append(encoder.data, number)
	case 'b':
		truth, ok := value.(bool)
		if !ok {
			return mismatch()
		}
		number := uint32(0)
		if truth {
			number = 1
		}
		encoder.uint32(number)
	case 'n':
		number, ok := value.(int16)
		if !ok {
			return mismatch()
		}
		encoder.align(2)
		encoder.data = binary.LittleEndian.AppendUint16(encoder.data, uint16(number)) //nolint:gosec // two's complement, as the wire carries it
	case 'q':
		number, ok := value.(uint16)
		if !ok {
			return mismatch()
		}
		encoder.align(2)
		encoder.data = binary.LittleEndian.AppendUint16(encoder.data, number)
	case 'i':
		number, ok := value.(int32)
		if !ok {
			return mismatch()
		}
		encoder.uint32(uint32(number)) //nolint:gosec // two's complement, as the wire carries it
	case 'u':
		number, ok := value.(uint32)
		if !ok {
			return mismatch()
		}
		encoder.uint32(number)
	case 'x':
		number, ok := value.(int64)
		if !ok {
			return mismatch()
		}
		encoder.align(8)
		encoder.data = binary.LittleEndian.AppendUint64(encoder.data, uint64(number)) //nolint:gosec // two's complement, as the wire carries it
	case 't':
		number, ok := value.(uint64)
		if !ok {
			return mismatch()
		}
		encoder.align(8)
		encoder.data = binary.LittleEndian.AppendUint64(encoder.data, number)
	case 'd':
		number, ok := value.(float64)
		if !ok {
			return mismatch()
		}
		encoder.align(8)
		encoder.data = binary.LittleEndian.AppendUint64(encoder.data, math.Float64bits(number))
	case 's':
		text, ok := value.(string)
		if !ok {
			return mismatch()
		}
		return encoder.string(text)
	case 'o':
		path, ok := value.(ObjectPath)
		if !ok {
			return mismatch()
		}
		return encoder.string(string(path))
	case 'g':
		text, ok := value.(string)
		if !ok {
			return mismatch()
		}
		return encoder.signature(text)
	case 'v':
		wrapped, ok := value.(*Variant)
		if !ok || wrapped == nil {
			return mismatch()
		}
		if types, err := splitSignature(wrapped.Signature); err != nil || len(types) != 1 {
			return altshiftErrors.NewWithTrace(fmt.Errorf("%w: a variant of %q", ErrMessage, wrapped.Signature))
		}
		if err := encoder.signature(wrapped.Signature); err != nil {
			return err
		}
		return encoder.encode(wrapped.Signature, wrapped.Value)
	case 'a':
		element := signature[1:]
		if data, ok := value.([]byte); ok && element == "y" {
			if len(data) > maxArray {
				return altshiftErrors.NewWithTrace(fmt.Errorf("%w: an array of %d bytes", ErrMessage, len(data)))
			}
			encoder.uint32(uint32(len(data))) //nolint:gosec // checked above
			encoder.data = append(encoder.data, data...)
			return nil
		}
		elements, ok := value.([]any)
		if !ok {
			return mismatch()
		}
		encoder.uint32(0)
		lengthAt := len(encoder.data) - 4
		encoder.align(alignment(element))
		start := len(encoder.data)
		for _, current := range elements {
			if err := encoder.encode(element, current); err != nil {
				return err
			}
		}
		if len(encoder.data)-start > maxArray {
			return altshiftErrors.NewWithTrace(fmt.Errorf("%w: an array of %d bytes", ErrMessage, len(encoder.data)-start))
		}
		binary.LittleEndian.PutUint32(encoder.data[lengthAt:], uint32(len(encoder.data)-start)) //nolint:gosec // checked above
	case '(', '{':
		fields, ok := value.([]any)
		if !ok {
			return mismatch()
		}
		types, err := splitSignature(signature[1 : len(signature)-1])
		if err != nil {
			return err
		}
		if len(fields) != len(types) {
			return mismatch()
		}
		encoder.align(8)
		for index, field := range fields {
			if err := encoder.encode(types[index], field); err != nil {
				return err
			}
		}
	default:
		return mismatch()
	}

	return nil
}

// decoder unmarshals values from a message, aligned from its start.
type decoder struct {
	data  []byte
	at    int
	order binary.ByteOrder
	depth int
}

func (decoder *decoder) align(boundary int) error {
	for decoder.at%boundary != 0 {
		if decoder.at >= len(decoder.data) || decoder.data[decoder.at] != 0 {
			return altshiftErrors.NewWithTrace(fmt.Errorf("%w: bad padding", ErrMessage))
		}
		decoder.at++
	}

	return nil
}

func (decoder *decoder) take(length int) ([]byte, error) {
	if length < 0 || length > len(decoder.data)-decoder.at {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: cut short", ErrMessage))
	}
	taken := decoder.data[decoder.at : decoder.at+length]
	decoder.at += length

	return taken, nil
}

func (decoder *decoder) uint32() (uint32, error) {
	if err := decoder.align(4); err != nil {
		return 0, err
	}
	data, err := decoder.take(4)
	if err != nil {
		return 0, err
	}

	return decoder.order.Uint32(data), nil
}

func (decoder *decoder) string() (string, error) {
	length, err := decoder.uint32()
	if err != nil {
		return "", err
	}
	if length > maxMessage {
		return "", altshiftErrors.NewWithTrace(fmt.Errorf("%w: a string of %d bytes", ErrMessage, length))
	}
	data, err := decoder.take(int(length) + 1)
	if err != nil {
		return "", err
	}
	if data[length] != 0 || bytes.IndexByte(data[:length], 0) >= 0 {
		return "", altshiftErrors.NewWithTrace(fmt.Errorf("%w: a string not ended by its one NUL", ErrMessage))
	}

	return string(data[:length]), nil
}

func (decoder *decoder) signature() (string, error) {
	length, err := decoder.take(1)
	if err != nil {
		return "", err
	}
	data, err := decoder.take(int(length[0]) + 1)
	if err != nil {
		return "", err
	}
	if data[length[0]] != 0 || bytes.IndexByte(data[:length[0]], 0) >= 0 {
		return "", altshiftErrors.NewWithTrace(fmt.Errorf("%w: a signature not ended by its one NUL", ErrMessage))
	}

	return string(data[:length[0]]), nil
}

// decode unmarshals a value of the complete type signature, as encode takes it; an object path is a string, an array
// of bytes a []byte, and a descriptor (h) the uint32 index it is sent as.
func (decoder *decoder) decode(signature string) (any, error) {
	decoder.depth++
	defer func() { decoder.depth-- }()
	if decoder.depth > maxDepth {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: values nested too deeply", ErrMessage))
	}

	switch signature[0] {
	case 'y':
		data, err := decoder.take(1)
		if err != nil {
			return nil, err
		}
		return data[0], nil
	case 'b':
		number, err := decoder.uint32()
		if err != nil {
			return nil, err
		}
		if number > 1 {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a boolean of %d", ErrMessage, number))
		}
		return number == 1, nil
	case 'n', 'q':
		if err := decoder.align(2); err != nil {
			return nil, err
		}
		data, err := decoder.take(2)
		if err != nil {
			return nil, err
		}
		if signature[0] == 'n' {
			return int16(decoder.order.Uint16(data)), nil //nolint:gosec // two's complement, as the wire carries it
		}
		return decoder.order.Uint16(data), nil
	case 'i':
		number, err := decoder.uint32()
		return int32(number), err //nolint:gosec // two's complement, as the wire carries it
	case 'u', 'h':
		return decoder.uint32()
	case 'x', 't', 'd':
		if err := decoder.align(8); err != nil {
			return nil, err
		}
		data, err := decoder.take(8)
		if err != nil {
			return nil, err
		}
		switch signature[0] {
		case 'x':
			return int64(decoder.order.Uint64(data)), nil //nolint:gosec // two's complement, as the wire carries it
		case 'd':
			return math.Float64frombits(decoder.order.Uint64(data)), nil
		}
		return decoder.order.Uint64(data), nil
	case 's', 'o':
		return decoder.string()
	case 'g':
		value, err := decoder.signature()
		if err != nil {
			return nil, err
		}
		if _, err := splitSignature(value); err != nil {
			return nil, err
		}
		return value, nil
	case 'v':
		inner, err := decoder.signature()
		if err != nil {
			return nil, err
		}
		if types, err := splitSignature(inner); err != nil || len(types) != 1 {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a variant of %q", ErrMessage, inner))
		}
		value, err := decoder.decode(inner)
		return &Variant{Signature: inner, Value: value}, err
	case 'a':
		length, err := decoder.uint32()
		if err != nil {
			return nil, err
		}
		if length > maxArray {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: an array of %d bytes", ErrMessage, length))
		}
		element := signature[1:]
		if element == "y" {
			data, err := decoder.take(int(length))
			if err != nil {
				return nil, err
			}
			return bytes.Clone(data), nil
		}
		if err := decoder.align(alignment(element)); err != nil {
			return nil, err
		}
		end := decoder.at + int(length)
		if end > len(decoder.data) {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: cut short", ErrMessage))
		}
		elements := []any{}
		for decoder.at < end {
			current, err := decoder.decode(element)
			if err != nil {
				return nil, err
			}
			elements = append(elements, current)
		}
		if decoder.at != end {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: an array's elements overrun it", ErrMessage))
		}
		return elements, nil
	case '(', '{':
		types, err := splitSignature(signature[1 : len(signature)-1])
		if err != nil {
			return nil, err
		}
		if err := decoder.align(8); err != nil {
			return nil, err
		}
		fields := make([]any, 0, len(types))
		for _, current := range types {
			field, err := decoder.decode(current)
			if err != nil {
				return nil, err
			}
			fields = append(fields, field)
		}
		return fields, nil
	default:
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: type %q is not read", ErrMessage, signature[0]))
	}
}

// Message is a D-Bus message: its header fields by code, and its body. Paths, names and the signature are strings,
// the reply serial and the number of descriptors uint32s.
type Message struct {
	Type   byte
	Flags  byte
	Serial uint32
	Fields map[byte]any
	Body   []any
	// Descriptors are the file descriptors that came with a reply to a call on a connection opened with
	// OpenWithDescriptors, which the caller is to close. A descriptor (h) in the body is an index into them. They are
	// not sent.
	Descriptors []*os.File
}

// closeDescriptors closes the descriptors of a message that goes no further.
func (message *Message) closeDescriptors() {
	if message == nil {
		return
	}
	for _, descriptor := range message.Descriptors {
		_ = descriptor.Close()
	}
	message.Descriptors = nil
}

// Field is a string header field, or "".
func (message *Message) Field(code byte) string {
	if message == nil {
		return ""
	}
	if value, ok := message.Fields[code].(string); ok {
		return value
	}

	return ""
}

// Path is the object the message is to or from.
func (message *Message) Path() string {
	return message.Field(FieldPath)
}

// Interface is the interface of the message's member.
func (message *Message) Interface() string {
	return message.Field(FieldInterface)
}

// Member is the method called or the signal sent.
func (message *Message) Member() string {
	return message.Field(FieldMember)
}

// Sender is the unique name of the connection that sent the message, which the bus sets on every message it passes
// on, whatever its sender put there: the one header field a peer cannot forge.
func (message *Message) Sender() string {
	return message.Field(FieldSender)
}

// Marshal writes the message, its body of the given signature.
func (message *Message) Marshal(signature string) ([]byte, error) {
	if message == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("message"))
	}
	types, err := splitSignature(signature)
	if err != nil {
		return nil, err
	}
	if len(types) != len(message.Body) {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %d values for %q", ErrMessage, len(message.Body), signature))
	}
	body := &encoder{}
	for index, value := range message.Body {
		if err := body.encode(types[index], value); err != nil {
			return nil, err
		}
	}

	fields := []any{}
	for _, code := range []byte{FieldPath, FieldInterface, FieldMember, FieldErrorName, FieldReplySerial, FieldDestination, FieldSender, FieldUnixFds} {
		value, ok := message.Fields[code]
		if !ok {
			continue
		}
		var kind string
		switch code {
		case FieldPath:
			text, ok := value.(string)
			if !ok {
				return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a path of %T", ErrMessage, value))
			}
			kind, value = "o", ObjectPath(text)
		case FieldReplySerial, FieldUnixFds:
			kind = "u"
		default:
			kind = "s"
		}
		fields = append(fields, []any{code, &Variant{Signature: kind, Value: value}})
	}
	if signature != "" {
		fields = append(fields, []any{FieldSignature, &Variant{Signature: "g", Value: signature}})
	}

	header := &encoder{data: []byte{'l', message.Type, message.Flags, 1}}
	header.uint32(uint32(len(body.data))) //nolint:gosec // a message is far shorter
	header.uint32(message.Serial)
	if err := header.encode("a(yv)", fields); err != nil {
		return nil, err
	}
	header.align(8)
	if len(header.data)+len(body.data) > maxMessage {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: a message of %d bytes", ErrMessage, len(header.data)+len(body.data)))
	}

	return slices.Concat(header.data, body.data), nil
}

// ReadMessage reads a message whole. A message that is read whole and does not parse leaves the reader at the next
// one.
func ReadMessage(reader io.Reader) (*Message, error) {
	read, _, err := readMessage(reader, maxMessage)
	if err != nil {
		return nil, err
	}

	return read, nil
}

// readMessage reads a message whole, reporting whether it did, and parses it if it is no longer than limit. Of a
// message read whole that is longer or whose body does not parse, the header is returned with the error, as far as it
// parsed and was no longer than limit itself.
func readMessage(reader io.Reader, limit int64) (*Message, bool, error) {
	fixed := make([]byte, 16)
	if _, err := io.ReadFull(reader, fixed); err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("io read full: %w", err))
	}
	var order binary.ByteOrder
	switch fixed[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("%w: byte order %q", ErrMessage, fixed[0]))
	}
	bodyLength, fieldsLength := int64(order.Uint32(fixed[4:])), int64(order.Uint32(fixed[12:]))
	headerLength := (16 + fieldsLength + 7) &^ 7
	if headerLength+bodyLength > maxMessage {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %d and %d bytes", ErrMessage, fieldsLength, bodyLength))
	}

	if headerLength+bodyLength > limit {
		tooLong := altshiftErrors.NewWithTrace(fmt.Errorf("%w: a message of %d bytes, past the limit of %d", ErrMessage, headerLength+bodyLength, limit))
		var read *Message
		skipped := headerLength + bodyLength - 16
		if headerLength <= limit {
			header, err := readExactly(reader, headerLength-16)
			if err != nil {
				return nil, false, err
			}
			// a body cut off fails to parse, or is none; the header is what is wanted
			read, _ = parseMessage(slices.Concat(fixed, header), order, int(headerLength))
			if read != nil {
				read.Body = nil
			}
			skipped = bodyLength
		}
		if _, err := io.CopyN(io.Discard, reader, skipped); err != nil {
			return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("io copy n: %w", err))
		}
		return read, true, tooLong
	}

	rest, err := readExactly(reader, headerLength+bodyLength-16)
	if err != nil {
		return nil, false, err
	}
	read, err := parseMessage(slices.Concat(fixed, rest), order, int(headerLength))

	return read, true, err
}

// readExactly reads length bytes, as they come rather than as many as a header says, which costs a short message
// nothing.
func readExactly(reader io.Reader, length int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, length))
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("io read all: %w", err))
	}
	if int64(len(data)) != length {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: cut short", ErrMessage))
	}

	return data, nil
}

// parseMessage reads a message's header fields and body. Of a body that does not parse, the header is returned with
// the error.
func parseMessage(data []byte, order binary.ByteOrder, headerLength int) (*Message, error) {
	if data[3] != 1 {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: protocol version %d", ErrMessage, data[3]))
	}
	read := &Message{Type: data[1], Flags: data[2], Serial: order.Uint32(data[8:]), Fields: map[byte]any{}}
	fieldsDecoder := &decoder{data: data[:headerLength], at: 12, order: order}
	fields, err := fieldsDecoder.decode("a(yv)")
	if err != nil {
		return nil, err
	}
	// the padding before the body
	if err := fieldsDecoder.align(8); err != nil {
		return nil, err
	}
	for _, field := range fields.([]any) { //nolint:forcetypeassert // an array decodes to []any
		pair := field.([]any)       //nolint:forcetypeassert // a struct decodes to []any
		code := pair[0].(byte)      //nolint:forcetypeassert // y decodes to a byte
		value := pair[1].(*Variant) //nolint:forcetypeassert // v decodes to a variant
		read.Fields[code] = value.Value
	}

	signature := read.Field(FieldSignature)
	types, err := splitSignature(signature)
	if err != nil {
		return read, err
	}
	bodyDecoder := &decoder{data: data, at: headerLength, order: order}
	var body []any
	for _, current := range types {
		value, err := bodyDecoder.decode(current)
		if err != nil {
			return read, err
		}
		body = append(body, value)
	}
	if bodyDecoder.at != len(data) {
		return read, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %d bytes after the body", ErrMessage, len(data)-bodyDecoder.at))
	}
	read.Body = body

	return read, nil
}

// SessionBusSocket is the session bus's Unix socket: address's first, as DBUS_SESSION_BUS_ADDRESS gives it, or the
// bus in the runtime directory without one. An abstract socket starts with @.
func SessionBusSocket(address string, runtimeDir string) (string, error) {
	if address == "" {
		if runtimeDir == "" {
			return "", altshiftErrors.NewWithTrace(fmt.Errorf("%w: no session bus: neither DBUS_SESSION_BUS_ADDRESS nor XDG_RUNTIME_DIR is set", ErrRefused))
		}
		return filepath.Join(runtimeDir, "bus"), nil
	}

	return unixSocket(address)
}

// SystemBusSocket is the system bus's Unix socket: address's first, as DBUS_SYSTEM_BUS_ADDRESS gives it, or
// DefaultSystemBusSocket without one.
func SystemBusSocket(address string) (string, error) {
	if address == "" {
		return DefaultSystemBusSocket, nil
	}

	return unixSocket(address)
}

// unixSocket is the first Unix socket of a bus address.
func unixSocket(address string) (string, error) {
	for candidate := range strings.SplitSeq(address, ";") {
		rest, ok := strings.CutPrefix(candidate, "unix:")
		if !ok {
			continue
		}
		for pair := range strings.SplitSeq(rest, ",") {
			key, value, found := strings.Cut(pair, "=")
			if !found || value == "" {
				continue
			}
			unescaped, err := url.PathUnescape(value)
			if err != nil {
				return "", altshiftErrors.NewWithTrace(fmt.Errorf("%w: address %q: %w", ErrRefused, address, err))
			}
			switch key {
			case "path":
				return unescaped, nil
			case "abstract":
				return "@" + unescaped, nil
			}
		}
	}

	return "", altshiftErrors.NewWithTrace(fmt.Errorf("%w: no Unix socket in the bus address %q", ErrRefused, address))
}

// Conn is a connection to a message bus. It is for one goroutine: a call reads until its reply, keeping the signals
// it reads meanwhile for Wait.
//
// A message read whole whose body does not parse, or that is longer than the connection's limit (LimitMessages), is
// dropped, unless it is the reply a call waits for, which fails the call: the bus checks a message's header, but not
// necessarily its body, so a peer on the bus can send this connection one that does not parse.
type Conn struct {
	conn       net.Conn
	reader     *bufio.Reader
	serial     uint32
	uniqueName string
	// limit is the longest message parsed
	limit int64
	// signals are those read while waiting for a reply, for Wait: the latest maxKept
	signals []*Message
	// descriptors are those received that no message read has claimed yet; nil where none are taken
	descriptors *descriptorQueue
}

// descriptorQueue holds the file descriptors a connection received, in the order they came, which is that of the
// messages they belong to.
type descriptorQueue struct {
	files []*os.File
}

// take removes the first count descriptors.
func (queue *descriptorQueue) take(count uint32) ([]*os.File, error) {
	if count == 0 {
		return nil, nil
	}
	if uint64(count) > uint64(len(queue.files)) {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: %d descriptors named, %d received", ErrMessage, count, len(queue.files)))
	}
	taken := slices.Clone(queue.files[:count])
	queue.files = slices.Delete(queue.files, 0, int(count))

	return taken, nil
}

// close closes the descriptors left.
func (queue *descriptorQueue) close() {
	for _, file := range queue.files {
		_ = file.Close()
	}
	queue.files = nil
}

// Open authenticates on a connection as the user this process runs as, and says hello. A reply that carries a file
// descriptor cannot be received on it: OpenWithDescriptors is for those.
func Open(conn net.Conn) (*Conn, error) {
	if conn == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("conn"))
	}

	return open(conn, conn, nil)
}

// open authenticates on conn, read through reader, and asks to be sent file descriptors where there is a queue for
// them, which reader fills.
func open(conn net.Conn, reader io.Reader, descriptors *descriptorQueue) (*Conn, error) {
	opened := &Conn{conn: conn, reader: bufio.NewReader(reader), limit: maxMessage, descriptors: descriptors}
	// the bus checks the identity against the socket's credentials, which are the effective user's
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Geteuid())))
	if _, err := io.WriteString(conn, "\x00AUTH EXTERNAL "+uid+"\r\n"); err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("conn write: %w", err))
	}
	line, err := opened.reader.ReadString('\n')
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("bufio read string: %w", err))
	}
	if !strings.HasPrefix(line, "OK ") {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: authentication: %s", ErrRefused, strings.TrimSpace(line)))
	}
	if descriptors != nil {
		if _, err := io.WriteString(conn, "NEGOTIATE_UNIX_FD\r\n"); err != nil {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("conn write: %w", err))
		}
		if line, err = opened.reader.ReadString('\n'); err != nil {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("bufio read string: %w", err))
		}
		if strings.TrimSpace(line) != "AGREE_UNIX_FD" {
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: file descriptors: %s", ErrRefused, strings.TrimSpace(line)))
		}
	}
	if _, err := io.WriteString(conn, "BEGIN\r\n"); err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("conn write: %w", err))
	}

	reply, err := opened.Call(BusName, BusPath, BusInterface, "Hello", "")
	if err != nil {
		return nil, err
	}
	if len(reply.Body) > 0 {
		opened.uniqueName, _ = reply.Body[0].(string)
	}

	return opened, nil
}

// LimitMessages has messages longer than bytes read past rather than parsed. Parsing makes a value of every element a
// message carries, which costs several times its length, and any peer on a bus may send a connection signals: one
// that expects only short messages had better say so. The limit is the specification's, 128 MiB, until it is set,
// and is never more.
func (opened *Conn) LimitMessages(bytes int) {
	opened.limit = min(max(int64(bytes), 16), maxMessage)
}

// UniqueName is the name the bus gave the connection.
func (opened *Conn) UniqueName() string {
	return opened.uniqueName
}

// Close closes the connection.
func (opened *Conn) Close() error {
	if opened.descriptors != nil {
		opened.descriptors.close()
	}
	if err := opened.conn.Close(); err != nil {
		return altshiftErrors.NewWithTrace(fmt.Errorf("conn close: %w", err))
	}

	return nil
}

// read is readMessage of the connection, with the message's descriptors. A message whose header does not say how many
// are its own fails the connection, as whose the ones after it are is then not known.
func (opened *Conn) read() (*Message, bool, error) {
	read, whole, err := readMessage(opened.reader, opened.limit)
	if opened.descriptors == nil || !whole {
		return read, whole, err
	}
	if read == nil {
		return nil, false, err
	}
	count, _ := read.Fields[FieldUnixFds].(uint32)
	taken, takeErr := opened.descriptors.take(count)
	if takeErr != nil {
		return nil, false, takeErr
	}
	read.Descriptors = taken
	if err != nil || read.Type != TypeMethodReturn {
		read.closeDescriptors()
	}

	return read, whole, err
}

// Call calls a method and returns its reply, keeping the signals read meanwhile for Wait, the latest 256 of them. An
// error reply is an *Error.
//
// A reply is taken from the peer called where the bus lets that be told: a call to a unique name, or to the bus, is
// answered by that peer alone, or by the bus with an error when it could not deliver it. A call to a well-known name
// is answered by whoever owns the name, which a reply does not say; where that matters, ask the bus for the owner
// (GetNameOwner) and call it by its unique name.
func (opened *Conn) Call(destination string, path string, iface string, member string, signature string, arguments ...any) (*Message, error) {
	opened.serial++
	request := &Message{
		Type:   TypeMethodCall,
		Serial: opened.serial,
		Fields: map[byte]any{FieldPath: path, FieldMember: member},
		Body:   arguments,
	}
	// both optional, and not to be sent empty
	if destination != "" {
		request.Fields[FieldDestination] = destination
	}
	method := member
	if iface != "" {
		request.Fields[FieldInterface] = iface
		method = iface + "." + member
	}
	data, err := request.Marshal(signature)
	if err != nil {
		return nil, err
	}
	if _, err := opened.conn.Write(data); err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("conn write: %w", err))
	}

	for {
		reply, whole, err := opened.read()
		if err != nil {
			if whole && (reply == nil || !answers(reply, request)) {
				continue
			}
			return nil, err
		}
		if reply.Type == TypeSignal {
			if len(opened.signals) >= maxKept {
				opened.signals = slices.Delete(opened.signals, 0, len(opened.signals)-maxKept+1)
			}
			opened.signals = append(opened.signals, reply)
			continue
		}
		if !answers(reply, request) {
			reply.closeDescriptors()
			continue
		}
		if reply.Type == TypeError {
			text := ""
			if len(reply.Body) > 0 {
				text, _ = reply.Body[0].(string)
			}
			replyError := &Error{Name: reply.Field(FieldErrorName), Text: text}
			return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%s: %w", method, replyError), destination, path)
		}
		return reply, nil
	}
}

// answers reports whether reply is the answer to request: of its serial, and from where it was sent where the bus
// lets that be told.
func answers(reply *Message, request *Message) bool {
	if reply.Type != TypeMethodReturn && reply.Type != TypeError {
		return false
	}
	if serial, ok := reply.Fields[FieldReplySerial].(uint32); !ok || serial != request.Serial {
		return false
	}

	destination := request.Field(FieldDestination)
	sender := reply.Sender()
	switch {
	case destination == BusName:
		return sender == BusName
	case strings.HasPrefix(destination, ":"):
		return sender == destination || (reply.Type == TypeError && sender == BusName)
	default:
		return true
	}
}

// AddMatch asks the bus for the signals rule matches.
func (opened *Conn) AddMatch(rule string) error {
	_, err := opened.Call(BusName, BusPath, BusInterface, "AddMatch", "s", rule)

	return err
}

// Wait returns the first signal match takes, of those kept and those read after, as they came. The signals before it
// are dropped, as is anything else read.
func (opened *Conn) Wait(match func(*Message) bool) (*Message, error) {
	for index, signal := range opened.signals {
		if match(signal) {
			opened.signals = slices.Delete(opened.signals, 0, index+1)
			return signal, nil
		}
	}
	opened.signals = nil

	for {
		read, whole, err := opened.read()
		if err != nil {
			if whole {
				continue
			}
			return nil, err
		}
		read.closeDescriptors()
		if read.Type == TypeSignal && match(read) {
			return read, nil
		}
	}
}

// Bound makes a context's deadline and cancellation the connection's: a call or wait blocked on it then fails. The
// returned function undoes it and reports true, unless ctx is done by then, when it reports false and the connection
// keeps a deadline that has passed.
func Bound(ctx context.Context, conn net.Conn) func() bool {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	// AfterFunc would too, but in a goroutine of its own, after what the caller does next
	if ctx.Err() != nil {
		_ = conn.SetDeadline(time.Now())
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })

	return func() bool {
		if !stop() || ctx.Err() != nil {
			return false
		}
		_ = conn.SetDeadline(time.Time{})

		return true
	}
}
