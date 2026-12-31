package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestErrorConstructors(t *testing.T) {
	tests := []struct {
		name    string
		err     *Error
		status  int
		exc     string
		message string
	}{
		{"Errorf", Errorf(418, "short and %s", "stout"), 418, "HTTPException", "short and stout"},
		{"NotFound default", NotFound(), 404, "NotFoundException", "Resource not found"},
		{"NotFound message", NotFound("Paste not found"), 404, "NotFoundException", "Paste not found"},
		{"Authentication default", Authentication(), 401, "AuthenticationException", "Not authenticated"},
		{"Authentication message", Authentication("Sign in first"), 401, "AuthenticationException", "Sign in first"},
		{"AwaitingAccess", AwaitingAccess(), 403, "AwaitingAccessException", "Awaiting access"},
		{"Blocked", Blocked(), 401, "BlockedException", "Blocked"},
		{"FeatureDisabled default", FeatureDisabled(), 403, "FeatureDisabledException", "Feature disabled"},
		{"FeatureDisabled message", FeatureDisabled("Uploads are off"), 403, "FeatureDisabledException", "Uploads are off"},
		{"PastePrivate", PastePrivate(), 403, "PastePrivateException", "Paste is private"},
		{"PermissionsDenied default", PermissionsDenied(), 403, "PermissionsDeniedException", "Permission denied"},
		{"PermissionsDenied message", PermissionsDenied("Not yours"), 403, "PermissionsDeniedException", "Not yours"},
		{"Validation", Validation("title is too long"), 400, "ValidationException", "title is too long"},
		{"Parse", Parse("bad json"), 400, "ParseException", "bad json"},
		{"RateLimited", RateLimited(), 429, "HTTPException", "Too many requests. Try again in a few seconds."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.err.Status != tt.status || tt.err.Name != tt.exc || tt.err.Message != tt.message || !tt.err.Public {
				t.Errorf("got %+v, want status %d, name %s, message %q, public", tt.err, tt.status, tt.exc, tt.message)
			}
			if got, want := tt.err.Error(), tt.exc+": "+tt.message; got != want {
				t.Errorf("Error() = %q, want %q", got, want)
			}
			status, body := NewExceptionResponse(tt.err)
			if status != tt.status {
				t.Errorf("response status %d, want %d", status, tt.status)
			}
			b, _ := json.Marshal(body)
			want := fmt.Sprintf(`{"success":false,"exception":%q,"message":%q,"error":true,"exists":false}`, tt.exc, tt.message)
			if string(b) != want {
				t.Errorf("body %s, want %s", b, want)
			}
		})
	}
}

func TestErrorWithoutMessage(t *testing.T) {
	e := &Error{Status: 400, Name: "SomethingException"}
	if e.Error() != "SomethingException" {
		t.Errorf("Error() = %q", e.Error())
	}
}

func TestNewExceptionResponse(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"plain error is a 500 without details", errors.New("db password wrong"), 500,
			`{"success":false,"exception":"InternalServerError","error":true,"exists":false}`},
		{"private message is hidden", &Error{Status: 409, Name: "ConflictException", Message: "internal detail"}, 409,
			`{"success":false,"exception":"ConflictException","error":true,"exists":false}`},
		{"public error without message", &Error{Status: 400, Name: "XException", Public: true}, 400,
			`{"success":false,"exception":"XException","error":true,"exists":false}`},
		{"wrapped error is unwrapped", fmt.Errorf("saving: %w", NotFound()), 404,
			`{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := NewExceptionResponse(tt.err)
			b, _ := json.Marshal(body)
			if status != tt.status || string(b) != tt.body {
				t.Errorf("got %d %s, want %d %s", status, b, tt.status, tt.body)
			}
		})
	}
}

func TestActionResponse(t *testing.T) {
	b, _ := json.Marshal(ActionResponse{Success: true})
	if string(b) != `{"success":true}` {
		t.Errorf("got %s", b)
	}
}
