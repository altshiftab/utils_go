package structured_field

import (
	"errors"
	"math"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

func TestParametersGet(t *testing.T) {
	t.Parallel()

	innerLists, err := ParseList([]byte(`("a" "b");report-to=endpoint;strict;q=0.5;report-to=other`))
	if err != nil {
		t.Fatalf("ParseList: %v", err)
	}

	innerList, ok := innerLists[0].(*InnerList)
	if !ok {
		t.Fatalf("member is %T, want an inner list", innerLists[0])
	}

	testCases := []struct {
		name          string
		key           string
		expected      any
		expectedFound bool
	}{
		{name: "a token given twice has its last value", key: "report-to", expected: Token("other"), expectedFound: true},
		{name: "a key alone is true", key: "strict", expected: true, expectedFound: true},
		{name: "a decimal", key: "q", expected: Decimal(0.5), expectedFound: true},
		{name: "a key that is not there", key: "missing"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			value, found := innerList.Parameters.Get(testCase.key)
			if value != testCase.expected || found != testCase.expectedFound {
				t.Errorf("Get(%q) = %v, %t, want %v, %t", testCase.key, value, found, testCase.expected, testCase.expectedFound)
			}
		})
	}
}

func TestDictionaryGet(t *testing.T) {
	t.Parallel()

	dictionary, err := ParseDictionary([]byte(`blocked-destinations=(script), endpoints=(a b), flag`))
	if err != nil {
		t.Fatalf("ParseDictionary: %v", err)
	}

	testCases := []struct {
		name          string
		key           string
		expectedItems int
		expectedFound bool
	}{
		{name: "an inner list", key: "endpoints", expectedItems: 2, expectedFound: true},
		{name: "a key that is not there", key: "missing"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			member, found := dictionary.Get(testCase.key)
			if found != testCase.expectedFound {
				t.Fatalf("Get(%q) found = %t, want %t", testCase.key, found, testCase.expectedFound)
			}
			if !found {
				return
			}

			innerList, ok := member.(*InnerList)
			if !ok || len(innerList.Items) != testCase.expectedItems {
				t.Errorf("Get(%q) = %#v, want an inner list of %d", testCase.key, member, testCase.expectedItems)
			}
		})
	}

	if member, found := dictionary.Get("flag"); !found {
		t.Error("Get(flag) found nothing")
	} else if item, ok := member.(*Item); !ok || item.Value != true {
		t.Errorf("Get(flag) = %#v, want the item true", member)
	}
}

func TestIsKeyIsTokenIsString(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		value          string
		expectedKey    bool
		expectedToken  bool
		expectedString bool
	}{
		{name: "empty", value: "", expectedString: true},
		{name: "lowercase with a hyphen", value: "report-to", expectedKey: true, expectedToken: true, expectedString: true},
		{name: "an asterisk first", value: "*a", expectedKey: true, expectedToken: true, expectedString: true},
		{name: "uppercase", value: "Endpoint", expectedToken: true, expectedString: true},
		{name: "a url without quotes", value: "https://api.example", expectedToken: true, expectedString: true},
		{name: "a digit first", value: "1a", expectedString: true},
		{name: "a space", value: "a b", expectedString: true},
		{name: "a semicolon", value: "a;b", expectedString: true},
		{name: "a line break", value: "a\nb"},
		{name: "not ascii", value: "ä"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := IsKey(testCase.value); got != testCase.expectedKey {
				t.Errorf("IsKey(%q) = %t, want %t", testCase.value, got, testCase.expectedKey)
			}
			if got := IsToken(testCase.value); got != testCase.expectedToken {
				t.Errorf("IsToken(%q) = %t, want %t", testCase.value, got, testCase.expectedToken)
			}
			if got := IsString(testCase.value); got != testCase.expectedString {
				t.Errorf("IsString(%q) = %t, want %t", testCase.value, got, testCase.expectedString)
			}
		})
	}
}

// What the test cases of the working group cannot write down as JSON, or do not.
func TestSerializeRefuses(t *testing.T) {
	t.Parallel()

	var nilItem *Item
	var nilInnerList *InnerList

	testCases := []struct {
		name string
		list List
	}{
		{name: "a nil member", list: List{nil}},
		{name: "a nil item", list: List{nilItem}},
		{name: "a nil inner list", list: List{nilInnerList}},
		{name: "a nil item of an inner list", list: List{&InnerList{Items: []*Item{nil}}}},
		{name: "a nil parameter", list: List{&Item{Value: true, Parameters: Parameters{nil}}}},
		{name: "a value of no structured field type", list: List{&Item{Value: 1.5}}},
		{name: "no value", list: List{&Item{}}},
		{name: "a decimal that is not a number", list: List{&Item{Value: Decimal(math.NaN())}}},
		{name: "an infinite decimal", list: List{&Item{Value: Decimal(math.Inf(1))}}},
		{name: "a display string that is not utf-8", list: List{&Item{Value: DisplayString("\xff")}}},
		{name: "a string with a line break", list: List{&Item{Value: "a\r\nb"}}},
		{name: "a token with a space", list: List{&Item{Value: Token("a b")}}},
		{
			name: "a parameter given twice",
			list: List{&Item{Value: true, Parameters: Parameters{{Key: "a", Value: int64(1)}, {Key: "a", Value: int64(2)}}}},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if serialized, err := SerializeList(testCase.list); err == nil {
				t.Errorf("SerializeList() = %q, want an error", serialized)
			}
		})
	}
}

func TestSerializeDecimal(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		decimal  Decimal
		expected string
	}{
		{name: "whole", decimal: 2, expected: "2.0"},
		{name: "a tie rounds to the even digit above", decimal: 0.5015, expected: "0.502"},
		{name: "a tie rounds to the even digit below", decimal: 0.5025, expected: "0.502"},
		{name: "above a tie", decimal: 0.50251, expected: "0.503"},
		{name: "rounding carries", decimal: 9.9996, expected: "10.0"},
		{name: "negative", decimal: -1.25, expected: "-1.25"},
		{name: "what rounds to nothing has no sign", decimal: -0.0001, expected: "0.0"},
		{name: "the most there is", decimal: 999999999999.999, expected: "999999999999.999"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			serialized, err := SerializeItem(&Item{Value: testCase.decimal})
			if err != nil {
				t.Fatalf("SerializeItem: %v", err)
			}
			if serialized != testCase.expected {
				t.Errorf("SerializeItem(%v) = %q, want %q", float64(testCase.decimal), serialized, testCase.expected)
			}
		})
	}
}

func TestParseErrorsAreSyntaxErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		value    string
		expected error
	}{
		{name: "an unclosed inner list", value: `("a"`, expected: ErrUnexpectedEnd},
		{name: "a trailing comma", value: `a, `, expected: ErrTrailingComma},
		{name: "a number too long", value: `1234567890123456`, expected: ErrNumberTooLong},
		{name: "an escape of what needs none", value: `"a\b"`, expected: ErrBadEscape},
		{name: "a byte sequence that is not base64", value: `:a:`, expected: ErrBadByteSequence},
		{name: "a display string that is not utf-8", value: `%"%ff"`, expected: ErrBadUtf8},
		{name: "a character no value begins with", value: `{`, expected: ErrUnexpectedCharacter},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := ParseList([]byte(testCase.value))
			if !errors.Is(err, altshiftErrors.ErrSyntaxError) || !errors.Is(err, testCase.expected) {
				t.Errorf("ParseList(%q) = %v, want a syntax error that is %v", testCase.value, err, testCase.expected)
			}
		})
	}
}

func TestSerializeDictionaryRefusesAKeyGivenTwice(t *testing.T) {
	t.Parallel()

	serialized, err := SerializeDictionary(Dictionary{
		{Key: "a", Value: &Item{Value: int64(1)}},
		{Key: "b", Value: &Item{Value: int64(2)}},
		{Key: "a", Value: &Item{Value: int64(3)}},
	})
	if !errors.Is(err, ErrDuplicateKey) {
		t.Errorf("SerializeDictionary() = %q, %v, want %v", serialized, err, ErrDuplicateKey)
	}
}

// Padding is optional, and is the padding the length calls for where it is there.
func TestParseByteSequencePadding(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		value     string
		expected  string
		expectErr bool
	}{
		{name: "padded", value: ":aGk=:", expected: "hi"},
		{name: "not padded", value: ":aGk:", expected: "hi"},
		{name: "empty", value: "::", expected: ""},
		{name: "only padding", value: ":=:", expectErr: true},
		{name: "a group of only padding", value: ":====:", expectErr: true},
		{name: "more padding than called for", value: ":aGk==:", expectErr: true},
		{name: "padding first", value: ":=aGk:", expectErr: true},
		{name: "padding in the middle", value: ":aG=k:", expectErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			item, err := ParseItem([]byte(testCase.value))
			if testCase.expectErr {
				if !errors.Is(err, ErrBadByteSequence) {
					t.Errorf("ParseItem(%q) = %v, %v, want %v", testCase.value, item, err, ErrBadByteSequence)
				}

				return
			}
			if err != nil {
				t.Fatalf("ParseItem(%q): %v", testCase.value, err)
			}
			if decoded, ok := item.Value.([]byte); !ok || string(decoded) != testCase.expected {
				t.Errorf("ParseItem(%q) = %#v, want %q", testCase.value, item.Value, testCase.expected)
			}
		})
	}
}
