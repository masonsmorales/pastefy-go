package httpx

import (
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestClientIP(t *testing.T) {
	t.Cleanup(func() { SetTrustedProxies("") })
	if bad := SetTrustedProxies(" 172.16.0.0/12, 127.0.0.1 ,, ::1, nope, 10.0.0.0/99,fe80::1%eth0"); !reflect.DeepEqual(bad, []string{"nope", "10.0.0.0/99", "fe80::1%eth0"}) {
		t.Errorf("bad entries %v", bad)
	}
	tests := []struct {
		name, remote, xff, want string
	}{
		{"no header", "172.17.0.1:5000", "", "172.17.0.1"},
		{"untrusted connection ignores header", "203.0.113.9:5000", "198.51.100.1", "203.0.113.9"},
		{"trusted proxy", "172.17.0.1:5000", "198.51.100.1", "198.51.100.1"},
		{"right-most untrusted hop", "127.0.0.1:5000", "6.6.6.6, 198.51.100.1, 172.18.0.5", "198.51.100.1"},
		{"hop with port", "127.0.0.1:5000", "198.51.100.1:4444", "198.51.100.1"},
		{"IPv6 hop with brackets", "[::1]:5000", "[2001:db8::7]:4444", "2001:db8::7"},
		{"IPv6 hop", "[::1]:5000", "2001:db8::7", "2001:db8::7"},
		{"IPv4-mapped proxy", "[::ffff:127.0.0.1]:5000", "198.51.100.1", "198.51.100.1"},
		{"all hops trusted", "127.0.0.1:5000", "172.16.0.2, 127.0.0.1", "127.0.0.1"},
		{"garbage hop", "127.0.0.1:5000", "not-an-ip", "127.0.0.1"},
	}
	for _, tt := range tests {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tt.remote
		if tt.xff != "" {
			r.Header.Set("X-Forwarded-For", tt.xff)
		}
		if got := ClientIP(r); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
	SetTrustedProxies("")
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	if got := ClientIP(r); got != "127.0.0.1" || HasTrustedProxies() {
		t.Errorf("no trusted proxies: got %q", got)
	}
}
