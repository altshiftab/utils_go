package structured_field

import (
	"encoding/base32"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The HTTP working group's own test cases, github.com/httpwg/structured-field-tests at commit
// d2631437ac370a3a231be9f1d71aa8bfbf91a007. Its README says how a case is written.
const conformanceDirectory = "testdata/structured-field-tests"

type conformanceCase struct {
	Name       string         `json:"name"`
	Raw        []string       `json:"raw"`
	HeaderType string         `json:"header_type"`
	Expected   jsontext.Value `json:"expected"`
	MustFail   bool           `json:"must_fail"`
	CanFail    bool           `json:"can_fail"`
	// Canonical is nil where the case has none, and empty where the value is written as no header.
	Canonical []string `json:"canonical"`
}

type typedValue struct {
	Type  string         `json:"__type"`
	Value jsontext.Value `json:"value"`
}

// errTestCase is what a test case this does not know how to read is refused with.
var errTestCase = errors.New("unreadable test case")

func decodeElements(value jsontext.Value) ([]jsontext.Value, error) {
	var elements []jsontext.Value
	if err := json.Unmarshal(value, &elements); err != nil {
		return nil, fmt.Errorf("json unmarshal: %w", err)
	}

	return elements, nil
}

// decodePair reads the array of two that an item, an inner list, a parameter and a dictionary
// member each are.
func decodePair(value jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	elements, err := decodeElements(value)
	if err != nil {
		return nil, nil, err
	}
	if len(elements) != 2 {
		return nil, nil, fmt.Errorf("%w: %d elements in %s, want 2", errTestCase, len(elements), value)
	}

	return elements[0], elements[1], nil
}

func decodeBareItem(value jsontext.Value) (any, error) {
	switch value.Kind() {
	case '"':
		var text string
		err := json.Unmarshal(value, &text)
		return text, err
	case 't', 'f':
		var boolean bool
		err := json.Unmarshal(value, &boolean)
		return boolean, err
	case '0':
		// A number written with a point is a decimal, and without one an integer.
		if strings.ContainsAny(string(value), ".eE") {
			decimal, err := strconv.ParseFloat(string(value), 64)
			return Decimal(decimal), err
		}

		return strconv.ParseInt(string(value), 10, 64)
	case '{':
		var typed typedValue
		if err := json.Unmarshal(value, &typed); err != nil {
			return nil, fmt.Errorf("json unmarshal: %w", err)
		}

		switch typed.Type {
		case "token":
			var token string
			err := json.Unmarshal(typed.Value, &token)
			return Token(token), err
		case "displaystring":
			var displayString string
			err := json.Unmarshal(typed.Value, &displayString)
			return DisplayString(displayString), err
		case "date":
			seconds, err := strconv.ParseInt(string(typed.Value), 10, 64)
			return Date(seconds), err
		case "binary":
			var encoded string
			if err := json.Unmarshal(typed.Value, &encoded); err != nil {
				return nil, fmt.Errorf("json unmarshal: %w", err)
			}

			decoded, err := base32.StdEncoding.DecodeString(encoded)
			if decoded == nil {
				decoded = []byte{}
			}

			return decoded, err
		}
	default:
	}

	return nil, fmt.Errorf("%w: unexpected bare item %s", errTestCase, value)
}

func decodeParameters(value jsontext.Value) (Parameters, error) {
	elements, err := decodeElements(value)
	if err != nil {
		return nil, err
	}

	var parameters Parameters
	for _, element := range elements {
		first, second, err := decodePair(element)
		if err != nil {
			return nil, err
		}

		var key string
		if err := json.Unmarshal(first, &key); err != nil {
			return nil, fmt.Errorf("json unmarshal: %w", err)
		}

		bareItem, err := decodeBareItem(second)
		if err != nil {
			return nil, err
		}
		parameters = append(parameters, &Parameter{Key: key, Value: bareItem})
	}

	return parameters, nil
}

func decodeItem(value jsontext.Value) (*Item, error) {
	first, second, err := decodePair(value)
	if err != nil {
		return nil, err
	}

	bareItem, err := decodeBareItem(first)
	if err != nil {
		return nil, err
	}

	parameters, err := decodeParameters(second)
	if err != nil {
		return nil, err
	}

	return &Item{Value: bareItem, Parameters: parameters}, nil
}

// decodeMember reads an item or an inner list, which are both a pair ending in parameters: the
// inner list is the one that begins with an array.
func decodeMember(value jsontext.Value) (Member, error) {
	first, second, err := decodePair(value)
	if err != nil {
		return nil, err
	}

	if first.Kind() != '[' {
		return decodeItem(value)
	}

	elements, err := decodeElements(first)
	if err != nil {
		return nil, err
	}

	innerList := &InnerList{}
	for _, element := range elements {
		item, err := decodeItem(element)
		if err != nil {
			return nil, err
		}
		innerList.Items = append(innerList.Items, item)
	}

	innerList.Parameters, err = decodeParameters(second)
	if err != nil {
		return nil, err
	}

	return innerList, nil
}

// decodeExpected turns what a case expects into the value the parser is to produce for it.
func decodeExpected(headerType string, value jsontext.Value) (any, error) {
	switch headerType {
	case "item":
		return decodeItem(value)
	case "list":
		elements, err := decodeElements(value)
		if err != nil {
			return nil, err
		}

		var list List
		for _, element := range elements {
			member, err := decodeMember(element)
			if err != nil {
				return nil, err
			}
			list = append(list, member)
		}

		return list, nil
	case "dictionary":
		elements, err := decodeElements(value)
		if err != nil {
			return nil, err
		}

		var dictionary Dictionary
		for _, element := range elements {
			first, second, err := decodePair(element)
			if err != nil {
				return nil, err
			}

			var key string
			if err := json.Unmarshal(first, &key); err != nil {
				return nil, fmt.Errorf("json unmarshal: %w", err)
			}

			member, err := decodeMember(second)
			if err != nil {
				return nil, err
			}
			dictionary = append(dictionary, &DictionaryMember{Key: key, Value: member})
		}

		return dictionary, nil
	}

	return nil, fmt.Errorf("%w: unexpected header type %q", errTestCase, headerType)
}

func parseAs(headerType string, data []byte) (any, error) {
	switch headerType {
	case "item":
		return ParseItem(data)
	case "list":
		return ParseList(data)
	case "dictionary":
		return ParseDictionary(data)
	}

	return nil, fmt.Errorf("%w: unexpected header type %q", errTestCase, headerType)
}

func serializeAs(value any) (string, error) {
	switch typedValue := value.(type) {
	case *Item:
		return SerializeItem(typedValue)
	case List:
		return SerializeList(typedValue)
	case Dictionary:
		return SerializeDictionary(typedValue)
	}

	return "", fmt.Errorf("%w: unexpected type %T", errTestCase, value)
}

func loadConformanceCases(t *testing.T, pattern string) map[string][]*conformanceCase {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(conformanceDirectory, pattern))
	if err != nil {
		t.Fatalf("filepath glob: %v", err)
	}
	if len(paths) == 0 {
		t.Fatalf("no test files match %s", pattern)
	}

	casesByFile := make(map[string][]*conformanceCase)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("os read file: %v", err)
		}

		var cases []*conformanceCase
		if err := json.Unmarshal(data, &cases); err != nil {
			t.Fatalf("json unmarshal %s: %v", path, err)
		}
		casesByFile[filepath.Base(path)] = cases
	}

	return casesByFile
}

// expectedSerialization is what a case's value is written as: its canonical form where it has one,
// and what it was read from otherwise. A value written as no header at all is the empty string.
func expectedSerialization(testCase *conformanceCase) string {
	if testCase.Canonical != nil {
		return strings.Join(testCase.Canonical, ", ")
	}

	return strings.Join(testCase.Raw, ", ")
}

func TestConformanceParsing(t *testing.T) {
	t.Parallel()

	for file, cases := range loadConformanceCases(t, "*.json") {
		for _, testCase := range cases {
			t.Run(file+"/"+testCase.Name, func(t *testing.T) {
				t.Parallel()

				// A field given on several lines is their values joined by a comma.
				parsed, err := parseAs(testCase.HeaderType, []byte(strings.Join(testCase.Raw, ", ")))

				if testCase.MustFail {
					if err == nil {
						t.Fatalf("parsed %q as %#v, want an error", testCase.Raw, parsed)
					}

					return
				}
				if err != nil {
					if testCase.CanFail {
						return
					}
					t.Fatalf("parse %q: %v", testCase.Raw, err)
				}

				expected, err := decodeExpected(testCase.HeaderType, testCase.Expected)
				if err != nil {
					t.Fatalf("decode expected: %v", err)
				}
				if !reflect.DeepEqual(parsed, expected) {
					serializedParsed, _ := serializeAs(parsed)
					t.Fatalf("parsed %q as %q, which is not what is expected: %s", testCase.Raw, serializedParsed, testCase.Expected)
				}

				serialized, err := serializeAs(expected)
				if err != nil {
					t.Fatalf("serialize: %v", err)
				}
				if want := expectedSerialization(testCase); serialized != want {
					t.Errorf("serialized as %q, want %q", serialized, want)
				}
			})
		}
	}
}

func TestConformanceSerialization(t *testing.T) {
	t.Parallel()

	for file, cases := range loadConformanceCases(t, "serialisation-tests/*.json") {
		for _, testCase := range cases {
			t.Run(file+"/"+testCase.Name, func(t *testing.T) {
				t.Parallel()

				expected, err := decodeExpected(testCase.HeaderType, testCase.Expected)
				if err != nil {
					t.Fatalf("decode expected: %v", err)
				}

				serialized, err := serializeAs(expected)

				if testCase.MustFail {
					if err == nil {
						t.Fatalf("serialized %s as %q, want an error", testCase.Expected, serialized)
					}

					return
				}
				if err != nil {
					t.Fatalf("serialize %s: %v", testCase.Expected, err)
				}
				if want := expectedSerialization(testCase); serialized != want {
					t.Errorf("serialized as %q, want %q", serialized, want)
				}
			})
		}
	}
}
