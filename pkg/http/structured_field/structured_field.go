// Package structured_field reads and writes the structured field values of RFC 9651: the lists,
// dictionaries and items a growing number of HTTP headers are defined as, rather than each having
// a grammar of its own.
package structured_field

// Token is a structured field token, such as the "allow" of "redirects=allow". It is a type of its
// own because a token and a string holding the same characters are different values on the wire.
type Token string

// DisplayString is a string that may hold any Unicode, which a plain string may not: a structured
// field string is printable ASCII only.
type DisplayString string

// Decimal is a number with up to three fractional digits and up to twelve integral ones.
type Decimal float64

// Date is a point in time as the number of seconds from the Unix epoch.
type Date int64

// Parameter is one key and value attached to an item or an inner list. Its value is a bare item,
// as Item.Value is; a parameter given as a key alone has the value true.
type Parameter struct {
	Key   string
	Value any
}

// Parameters are in the order they were given, which serialization keeps.
type Parameters []*Parameter

// Get returns the value of the parameter with the given key, and whether there is one.
func (parameters Parameters) Get(key string) (any, bool) {
	for _, parameter := range parameters {
		if parameter != nil && parameter.Key == key {
			return parameter.Value, true
		}
	}

	return nil, false
}

// Item is a bare item and its parameters. The value is one of int64, Decimal, string, Token,
// []byte, bool, Date and DisplayString.
type Item struct {
	Value      any
	Parameters Parameters
}

// InnerList is a parenthesized list of items, with parameters of its own.
type InnerList struct {
	Items      []*Item
	Parameters Parameters
}

// Member is what a list holds and what a dictionary maps a key to: an *Item or an *InnerList.
type Member interface {
	isMember()
}

func (*Item) isMember()      {}
func (*InnerList) isMember() {}

// List is a structured field list.
type List []Member

// DictionaryMember is one key of a dictionary and what it maps to.
type DictionaryMember struct {
	Key   string
	Value Member
}

// Dictionary is a structured field dictionary, in the order its keys were given.
type Dictionary []*DictionaryMember

// Get returns what the given key maps to, and whether the dictionary has the key.
func (dictionary Dictionary) Get(key string) (Member, bool) {
	for _, member := range dictionary {
		if member != nil && member.Key == key {
			return member.Value, true
		}
	}

	return nil, false
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isLowercaseAlpha(c byte) bool {
	return c >= 'a' && c <= 'z'
}

func isAlpha(c byte) bool {
	return isLowercaseAlpha(c) || (c >= 'A' && c <= 'Z')
}

func isKeyStart(c byte) bool {
	return isLowercaseAlpha(c) || c == '*'
}

func isKeyCharacter(c byte) bool {
	return isLowercaseAlpha(c) || isDigit(c) || c == '_' || c == '-' || c == '.' || c == '*'
}

func isTokenStart(c byte) bool {
	return isAlpha(c) || c == '*'
}

// isTokenCharacter reports whether c may follow the first character of a token: a tchar of
// RFC 9110, a colon or a slash.
func isTokenCharacter(c byte) bool {
	if isAlpha(c) || isDigit(c) {
		return true
	}

	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~', ':', '/':
		return true
	}

	return false
}

// isPrintable reports whether c may appear in a string: the visible ASCII characters and the space.
func isPrintable(c byte) bool {
	return c >= 0x20 && c <= 0x7e
}

// IsKey reports whether the value can be the key of a parameter or of a dictionary member.
func IsKey(value string) bool {
	if value == "" || !isKeyStart(value[0]) {
		return false
	}

	for index := 1; index < len(value); index++ {
		if !isKeyCharacter(value[index]) {
			return false
		}
	}

	return true
}

// IsToken reports whether the value can be written as a token.
func IsToken(value string) bool {
	if value == "" || !isTokenStart(value[0]) {
		return false
	}

	for index := 1; index < len(value); index++ {
		if !isTokenCharacter(value[index]) {
			return false
		}
	}

	return true
}

// IsString reports whether the value can be written as a string, which holds printable ASCII only.
func IsString(value string) bool {
	for index := range len(value) {
		if !isPrintable(value[index]) {
			return false
		}
	}

	return true
}
