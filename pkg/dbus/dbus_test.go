package dbus

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestEncodeKnownBytes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		signature string
		value     any
		want      []byte
	}{
		{name: "a string, then a number aligned after it", signature: "(su)", value: []any{"ab", uint32(7)},
			want: []byte{2, 0, 0, 0, 'a', 'b', 0, 0, 7, 0, 0, 0}},
		// the array's length leaves out the padding before its first struct
		{name: "properties", signature: "a(sv)", value: []any{[]any{"A", &Variant{Signature: "u", Value: uint32(1)}}},
			want: []byte{16, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 'A', 0, 1, 'u', 0, 0, 0, 0, 1, 0, 0, 0}},
		{name: "an empty array still aligns for its elements", signature: "a(sv)", value: []any{},
			want: []byte{0, 0, 0, 0, 0, 0, 0, 0}},
		{name: "a negative int32 and a bool", signature: "(ib)", value: []any{int32(-2), true},
			want: []byte{0xfe, 0xff, 0xff, 0xff, 1, 0, 0, 0}},
		{name: "a signature and an object path", signature: "(go)", value: []any{"as", ObjectPath("/a")},
			want: []byte{2, 'a', 's', 0, 2, 0, 0, 0, '/', 'a', 0}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			encoded := &encoder{}
			if err := encoded.encode(testCase.signature, testCase.value); err != nil {
				t.Fatalf("encode: %v", err)
			}
			if !bytes.Equal(encoded.data, testCase.want) {
				t.Errorf("got % x\nwant % x", encoded.data, testCase.want)
			}
		})
	}
}

func TestEncodeRefusesMismatches(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		signature string
		value     any
	}{
		{name: "an int for a uint32", signature: "u", value: 7},
		{name: "a string with a NUL", signature: "s", value: "a\x00b"},
		{name: "a string for an object path", signature: "o", value: "/a"},
		{name: "a struct of too few fields", signature: "(su)", value: []any{"a"}},
		{name: "a variant of two types", signature: "v", value: &Variant{Signature: "su", Value: "a"}},
		{name: "an unknown type", signature: "h", value: uint32(0)},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if err := (&encoder{}).encode(testCase.signature, testCase.value); !errors.Is(err, ErrMessage) {
				t.Errorf("got %v, want %v", err, ErrMessage)
			}
		})
	}
}

func TestMessageRoundTrip(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		signature string
		body      []any
		// want is the body as it decodes: an object path is a string
		want []any
	}{
		{name: "no body"},
		{name: "a job's removal", signature: "uoss", body: []any{uint32(7), ObjectPath("/org/freedesktop/systemd1/job/7"), "x.service", "done"},
			want: []any{uint32(7), "/org/freedesktop/systemd1/job/7", "x.service", "done"}},
		{name: "a transient unit", signature: "ssa(sv)a(sa(sv))", body: []any{"x.service", "fail", []any{
			[]any{"Nice", &Variant{Signature: "i", Value: int32(10)}},
			[]any{"ExecStart", &Variant{Signature: "a(sasb)", Value: []any{[]any{"/bin/x", []any{"/bin/x", "a b"}, false}}}},
		}, []any{}}},
		{name: "wide numbers and a byte", signature: "xtyb", body: []any{int64(-1), uint64(1 << 40), byte(9), false}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sent := &Message{Type: TypeMethodCall, Serial: 3, Fields: map[byte]any{FieldPath: "/a/b", FieldMember: "Go", FieldDestination: "x.y"}, Body: testCase.body}
			data, err := sent.Marshal(testCase.signature)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if len(data)%8 != 0 && len(testCase.body) == 0 {
				t.Errorf("a message without a body of %d bytes: the header is not padded", len(data))
			}
			read, err := ReadMessage(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("read message: %v", err)
			}
			want := testCase.want
			if want == nil {
				want = testCase.body
			}
			if read.Type != TypeMethodCall || read.Serial != 3 || read.Path() != "/a/b" || read.Member() != "Go" || read.Field(FieldDestination) != "x.y" || read.Field(FieldSignature) != testCase.signature {
				t.Errorf("header %+v", read)
			}
			if !reflect.DeepEqual(read.Body, want) {
				t.Errorf("body %#v\nwant %#v", read.Body, want)
			}
		})
	}
}

func TestReadMessageRefusesMalformed(t *testing.T) {
	t.Parallel()

	valid, err := (&Message{Type: TypeSignal, Serial: 1, Fields: map[byte]any{FieldMember: "X"}, Body: []any{"text"}}).Marshal("s")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	withSignature := func(signature string) []byte {
		data, err := (&Message{Type: TypeSignal, Serial: 1, Fields: map[byte]any{}}).Marshal("")
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		// a header with only a signature field, written by hand: the encoder refuses bad ones
		fields := &encoder{data: append([]byte(nil), data[:12]...)}
		fields.uint32(0)
		start := len(fields.data)
		fields.align(8)
		fields.data = append(fields.data, FieldSignature, 1, 'g', 0, byte(len(signature))) //nolint:gosec // a test's short signature
		fields.data = append(append(fields.data, signature...), 0)
		binary.LittleEndian.PutUint32(fields.data[12:], uint32(len(fields.data)-start)) //nolint:gosec // short
		fields.align(8)
		return fields.data
	}

	testCases := []struct {
		name string
		data []byte
	}{
		{name: "cut short", data: valid[:len(valid)-2]},
		{name: "a byte order that is none", data: append([]byte{'X'}, valid[1:]...)},
		{name: "a body longer than any", data: append(append(append([]byte(nil), valid[:4]...), 0xff, 0xff, 0xff, 0x7f), valid[8:]...)},
		{name: "a body the signature does not cover", data: withSignature("u")},
		{name: "an unclosed struct", data: withSignature("(s")},
		{name: "nesting past the limit", data: withSignature(strings.Repeat("a", 70) + "y")},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if read, err := ReadMessage(bytes.NewReader(testCase.data)); err == nil {
				t.Errorf("read %+v", read)
			}
		})
	}
}

func FuzzReadMessage(f *testing.F) {
	for _, signature := range []string{"", "s", "uoss", "a(sv)", "ssa(sv)a(sa(sv))"} {
		data, err := (&Message{Type: TypeSignal, Serial: 1, Fields: map[byte]any{}}).Marshal("")
		if err == nil {
			f.Add(append(data, signature...))
		}
	}
	valid, err := (&Message{Type: TypeSignal, Serial: 1, Fields: map[byte]any{FieldMember: "X"}, Body: []any{"text"}}).Marshal("s")
	if err == nil {
		f.Add(valid)
	}

	f.Fuzz(func(_ *testing.T, data []byte) {
		data = data[:len(data):len(data)]
		_, _ = ReadMessage(bytes.NewReader(data))
	})
}

func TestSessionBusSocket(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		address    string
		runtimeDir string
		want       string
		wantErr    bool
	}{
		{name: "a path", address: "unix:path=/run/user/1000/bus", want: "/run/user/1000/bus"},
		{name: "a path after a guid and a TCP address", address: "tcp:host=localhost,port=1;unix:guid=00ff,path=/tmp/a%20b", want: "/tmp/a b"},
		{name: "an abstract socket", address: "unix:abstract=/tmp/dbus-x", want: "@/tmp/dbus-x"},
		{name: "the runtime directory's bus without an address", runtimeDir: "/run/user/1000", want: "/run/user/1000/bus"},
		{name: "nothing to go on", wantErr: true},
		{name: "no Unix socket", address: "tcp:host=localhost,port=1", wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := SessionBusSocket(testCase.address, testCase.runtimeDir)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("got %q", got)
				}
				return
			}
			if err != nil || got != testCase.want {
				t.Errorf("got %q, %v; want %q", got, err, testCase.want)
			}
		})
	}
}
