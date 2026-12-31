package oauth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// jsonObject is a decoded JSON object. Numbers stay json.Number so their literal form is kept, as the Java
// JSON libraries kept it (an ID of 12345 stays "12345", not "12345.0").
type jsonObject map[string]any

// parseObject decodes a JSON object.
func parseObject(data []byte) (jsonObject, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	o, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	return jsonObject(o), nil
}

// has reports whether the key is present, even with a null value (Gson's and AbstractObject's has()).
func (o jsonObject) has(key string) bool {
	_, ok := o[key]
	return ok
}

// gsonString is the Java OidcProvider.string helper: nil for a missing or null value, the text of a string, number
// or boolean, and the JSON of an object or array.
func (o jsonObject) gsonString(key string) *string {
	v, ok := o[key]
	if !ok || v == nil {
		return nil
	}
	s := jsonText(v)
	return &s
}

// jsonText is the text of a primitive, or the compact JSON of an object or array.
func jsonText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

// errCoerce is a value of the wrong type where the Java code would have thrown (and the request ended with 500).
type errCoerce struct{ what string }

func (e errCoerce) Error() string { return "unexpected JSON value for " + e.what }

// asLong reads a number the way Gson's getAsLong does: numbers are truncated to whole numbers and strings are
// parsed; anything else is an error.
func asLong(v any, what string) (int64, error) {
	switch t := v.(type) {
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n, nil
		}
		f, err := t.Float64()
		if err != nil || math.IsNaN(f) {
			return 0, errCoerce{what}
		}
		return int64(f), nil
	case string:
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil {
			return 0, errCoerce{what}
		}
		return n, nil
	default:
		return 0, errCoerce{what}
	}
}

// asPrimitiveString reads a value with Gson's getAsString: primitives give their text, anything else (null, an
// object or an array) is an error.
func asPrimitiveString(v any, what string) (string, error) {
	switch v.(type) {
	case string, json.Number, bool:
		return jsonText(v), nil
	default:
		return "", errCoerce{what}
	}
}

// abstractString reads a value the way javawebstack's AbstractElement.string() does, for the plain OAuth2 providers:
// nil for null, the text of a primitive (a whole number in its plain form), and an error for objects and arrays.
func abstractString(v any, what string) (*string, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &t, nil
	case bool:
		s := strconv.FormatBool(t)
		return &s, nil
	case json.Number:
		s, err := javaNumberString(t)
		if err != nil {
			return nil, errCoerce{what}
		}
		return &s, nil
	default:
		return nil, errCoerce{what}
	}
}

// javaNumberString formats a JSON number the way javawebstack's parser and Number.toString() did: whole numbers in
// plain form, numbers with a decimal point as a Java double.
func javaNumberString(n json.Number) (string, error) {
	s := n.String()
	if !strings.Contains(s, ".") {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return strconv.FormatInt(i, 10), nil
		}
		return "", fmt.Errorf("bad number %q", s)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return "", err
	}
	return javaDouble(f), nil
}

// javaDouble formats a float like Java's Double.toString for the common range (1e-3 <= |f| < 1e7).
func javaDouble(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e7 {
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	a := math.Abs(f)
	if a >= 1e-3 && a < 1e7 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'E', -1, 64)
	mant, exp, _ := strings.Cut(s, "E")
	if !strings.Contains(mant, ".") {
		mant += ".0"
	}
	if e, err := strconv.Atoi(exp); err == nil {
		exp = strconv.Itoa(e)
	}
	return mant + "E" + exp
}

// javaSplitDot splits on "." like Java's String.split("\\."), which drops trailing empty strings.
func javaSplitDot(s string) []string {
	parts := strings.Split(s, ".")
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// base64URLDecode decodes base64url with or without padding, like Java's Base64.getUrlDecoder().
func base64URLDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// base64URL encodes without padding.
func base64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// javaURLEncode is java.net.URLEncoder.encode(s, UTF-8): letters, digits and ".-*_" stay, spaces become "+", every
// other byte is %XX in upper case.
func javaURLEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '*', c == '_':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// param is one key/value pair of an ordered form or query.
type param struct{ key, value string }

// formEncode encodes pairs in order with javaURLEncode.
func formEncode(params []param) string {
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = javaURLEncode(p.key) + "=" + javaURLEncode(p.value)
	}
	return strings.Join(parts, "&")
}
