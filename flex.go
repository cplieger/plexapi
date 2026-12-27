package plexapi

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
)

// FlexInt decodes a Plex JSON field that may arrive as a number or a quoted
// numeric string. Null, absent, and empty-string values decode to 0.
type FlexInt int

// UnmarshalJSON accepts a JSON number, a quoted numeric string, null, or an
// empty string. Anything else (non-numeric text, floats, objects) is a
// *json.UnmarshalTypeError naming the JSON kind and none of the value.
func (f *FlexInt) UnmarshalJSON(data []byte) error {
	n, err := flexNumber(data, flexIntType, strconv.IntSize)
	if err == nil {
		*f = FlexInt(n)
	}
	return err
}

// FlexInt64 is FlexInt for 64-bit values (file sizes, unix timestamps).
// Null, absent, and empty-string values decode to 0; a pointer field of
// this type stays nil when the field is absent or null.
type FlexInt64 int64

var _ json.Unmarshaler = (*FlexInt64)(nil)

// UnmarshalJSON reads what [FlexInt.UnmarshalJSON] reads.
func (f *FlexInt64) UnmarshalJSON(data []byte) error {
	n, err := flexNumber(data, flexInt64Type, 64)
	if err == nil {
		*f = FlexInt64(n)
	}
	return err
}

var (
	flexIntType   = reflect.TypeFor[FlexInt]()
	flexInt64Type = reflect.TypeFor[FlexInt64]()
)

// flexNumber reads data, one JSON value, for a field of type t that holds bits bits.
func flexNumber(data []byte, t reflect.Type, bits int) (int64, error) {
	text := string(data)
	if text == "" || text == "null" {
		return 0, nil
	}
	switch jsonKind(data) {
	case jsonKindString:
		if err := json.Unmarshal(data, &text); err != nil {
			return 0, flexTypeError(data, t, nil)
		}
		if text == "" {
			return 0, nil
		}
	case jsonKindNumber:
	default:
		return 0, flexTypeError(data, t, nil)
	}
	n, err := strconv.ParseInt(text, 10, bits)
	if err != nil {
		return 0, flexTypeError(data, t, err)
	}
	return n, nil
}

// flexTypeError reports a value a FlexInt or FlexInt64 cannot hold as an
// *json.UnmarshalTypeError whose Value names only the JSON kind, and keeps the
// parse failure as its strconv sentinel: the server wrote the value's text,
// which can carry a credential into a consumer's logs, and a *strconv.NumError
// renders that text.
func flexTypeError(data []byte, t reflect.Type, parseErr error) error {
	ute := &json.UnmarshalTypeError{Value: jsonKind(data), Type: t}
	if ne, ok := errors.AsType[*strconv.NumError](parseErr); ok {
		ute.Err = ne.Err
	}
	return ute
}

// The six words encoding/json writes first in an UnmarshalTypeError's Value,
// each naming the kind of JSON value it refused.
const (
	jsonKindArray  = "array"
	jsonKindBool   = "bool"
	jsonKindNull   = "null"
	jsonKindNumber = "number"
	jsonKindObject = "object"
	jsonKindString = "string"
)

// jsonKind names the kind of the JSON value data starts, the word
// encoding/json puts first in an UnmarshalTypeError's Value.
func jsonKind(data []byte) string {
	switch data[0] {
	case '"':
		return jsonKindString
	case 't', 'f':
		return jsonKindBool
	case 'n':
		return jsonKindNull
	case '{':
		return jsonKindObject
	case '[':
		return jsonKindArray
	}
	return jsonKindNumber
}

// FlexBool decodes a Plex JSON flag sent as true/false, 0/1, "0"/"1", or
// "true"/"false". Null decodes to false.
//
// Decoding never fails: any other value decodes to false and Valid reports
// false. A wrong wire type on one session field must not make the whole
// MediaContainer undecodable. The zero value is a valid false. FlexBool is
// decode-only: it has no MarshalJSON, so encoding one writes {}.
type FlexBool struct {
	value   bool
	invalid bool
}

var _ json.Unmarshaler = (*FlexBool)(nil)

// Bool returns the decoded value; false when Valid is false.
func (b *FlexBool) Bool() bool { return b.value }

// Valid reports whether the wire value was one of the accepted forms.
func (b *FlexBool) Valid() bool { return !b.invalid }

// UnmarshalJSON decodes the accepted forms and never returns an error.
func (b *FlexBool) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true", "1", `"1"`, `"true"`:
		*b = FlexBool{value: true}
	case "false", "0", `"0"`, `"false"`, "null":
		*b = FlexBool{}
	default:
		*b = FlexBool{invalid: true}
	}
	return nil
}
