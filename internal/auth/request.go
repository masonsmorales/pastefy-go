package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// body is a request body read the way the Java mapper and validator read it: snake_case keys, numbers and booleans
// accepted where a string is expected, and @RequiredRule fields refused when missing, null or an empty string.
type body map[string]json.RawMessage

// validationError is the Java server's ValidationException body (no message). The Java server answered 500; this
// server answers 400, like the other validation failures.
func validationError() error {
	return &httpx.Error{Status: 400, Name: "ValidationException"}
}

// wrongTypeError is the Java mapper's MapperWrongTypeException (an object or array where a string belongs). The Java
// server answered 500; this server answers 400.
func wrongTypeError() error {
	return &httpx.Error{Status: 400, Name: "MapperWrongTypeException"}
}

func readBody(c *httpx.Ctx) (body, error) {
	var b body
	if err := c.Bind(&b); err != nil {
		var he *httpx.Error
		if errors.As(err, &he) && (he.Name == "ValidationException" || he.Name == "ParseException") {
			// Broken JSON, or JSON that isn't an object: the Java exception name without a message
			return nil, &httpx.Error{Status: 400, Name: he.Name}
		}
		return nil, err
	}
	if b == nil {
		b = body{}
	}
	return b, nil
}

// str returns a string field, or nil when it is missing or null.
func (b body) str(key string) (*string, error) {
	raw, ok := b[key]
	if !ok {
		return nil, nil
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	switch raw[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, wrongTypeError()
		}
		return &s, nil
	case '{', '[':
		return nil, wrongTypeError()
	default:
		// Numbers and booleans become their text
		s := string(raw)
		return &s, nil
	}
}

// requireAll checks the @RequiredRule fields before any value is converted, as the Java validator does: a field
// that is missing, null or an empty string is a validation error.
func (b body) requireAll(keys ...string) error {
	for _, key := range keys {
		raw := bytes.TrimSpace(b[key])
		if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
			return validationError()
		}
	}
	return nil
}

// required returns a string field that requireAll has checked.
func (b body) required(key string) (string, error) {
	s, err := b.str(key)
	if err != nil {
		return "", err
	}
	if s == nil || *s == "" {
		return "", validationError()
	}
	return *s, nil
}

// boolean returns a boolean field (false when missing). "true" as a string and non-zero numbers count as true.
func (b body) boolean(key string) (bool, error) {
	raw, ok := b[key]
	if !ok {
		return false, nil
	}
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0 || string(raw) == "null" || string(raw) == "false":
		return false, nil
	case string(raw) == "true":
		return true, nil
	case raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return false, wrongTypeError()
		}
		return strings.EqualFold(s, "true"), nil
	case raw[0] == '{' || raw[0] == '[':
		return false, wrongTypeError()
	default:
		var f float64
		if err := json.Unmarshal(raw, &f); err != nil {
			return false, wrongTypeError()
		}
		return f != 0, nil
	}
}
