package api

import (
	"reflect"
	"testing"
)

func TestParseFooter(t *testing.T) {
	cases := []struct {
		in   string
		want map[string]string
	}{
		{"", map[string]string{}},
		{"Imprint=https://a.example/imprint", map[string]string{"Imprint": "https://a.example/imprint"}},
		{"A=1,B=2,,noequals", map[string]string{"A": "1", "B": "2"}},
		// Only the text up to a second "=" is kept, as in the Java server
		{"Q=https://x.example/?a=b", map[string]string{"Q": "https://x.example/?a"}},
		{"=x", map[string]string{"": "x"}},
		// The Java server failed here; an empty link is kept instead
		{"Empty=,Ok=y", map[string]string{"Empty": "", "Ok": "y"}},
	}
	for _, c := range cases {
		if got := parseFooter(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseFooter(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestValidZone(t *testing.T) {
	for _, z := range []string{"America/Los_Angeles", "UTC", "Etc/GMT+5", "EST5EDT", "Asia/Kolkata", "Asia/Calcutta", "US/Pacific", "GMT"} {
		if !validZone(z) {
			t.Errorf("validZone(%q) = false, want true", z)
		}
	}
	for _, z := range []string{"", "Mars/Olympus", "EST", "MST", "HST", "ROC", "GMT+0", "GMT-0", "Factory", "localtime", "posixrules", "Local", "europe/berlin", "+05:00", "../etc/passwd"} {
		if validZone(z) {
			t.Errorf("validZone(%q) = true, want false", z)
		}
	}
}

func TestEditUserRequestValidate(t *testing.T) {
	s := func(v string) *string { return &v }
	ok := []editUserRequest{{}, {Name: s("Al")}, {UniqueName: s("ab")}, {Type: s("BLOCKED")}, {Type: s("AWAITING_ACCESS")}}
	for _, r := range ok {
		if err := r.validate(); err != nil {
			t.Errorf("validate(%+v) = %v", r, err)
		}
	}
	long := make([]byte, 34)
	for i := range long {
		long[i] = 'a'
	}
	bad := []editUserRequest{{Name: s("x")}, {Name: s("")}, {UniqueName: s(string(long))}, {Type: s("BOGUS")}, {Type: s("admin")}}
	for _, r := range bad {
		if err := r.validate(); err == nil {
			t.Errorf("validate(%+v) passed, want an error", r)
		}
	}
}
