package mail

import (
	"bufio"
	"encoding/base64"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

func TestNewDefaults(t *testing.T) {
	cfg := config.New()
	s := New(cfg)
	if s.Port != 587 || s.Security != "starttls" || s.Enabled() {
		t.Fatalf("defaults: %+v enabled=%v", s, s.Enabled())
	}
	cfg.Set("smtp.security", "SSL")
	cfg.Set("smtp.host", "mail.example.com")
	if s := New(cfg); s.Port != 465 || s.Security != "ssl" || s.Enabled() {
		t.Fatalf("ssl: %+v", s)
	}
	cfg.Set("smtp.from", "  ")
	if New(cfg).Enabled() {
		t.Fatal("blank SMTP_FROM counts as set")
	}
	cfg.Set("smtp.from", "noreply@example.com")
	cfg.Set("smtp.port", "2525")
	if s := New(cfg); !s.Enabled() || s.Port != 2525 {
		t.Fatalf("configured: %+v", s)
	}
	if err := (&Service{}).Send("a@b.cd", "s", "b"); err != ErrNotConfigured {
		t.Fatalf("unconfigured send: %v", err)
	}
}

// sink is a tiny SMTP server. starttls says whether it advertises STARTTLS (it can't actually do it).
type sink struct {
	ln       net.Listener
	starttls bool
	mu       sync.Mutex
	authLine string
	data     string
	rcpt     string
}

func newSink(t *testing.T, starttls bool) *sink {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sink{ln: ln, starttls: starttls}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *sink) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	w := func(l string) { c.Write([]byte(l + "\r\n")) }
	w("220 sink")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			w("250-sink")
			if s.starttls {
				w("250-STARTTLS")
			}
			w("250 AUTH PLAIN LOGIN")
		case up == "AUTH LOGIN":
			w("334 VXNlcm5hbWU6")
			u, _ := r.ReadString('\n')
			w("334 UGFzc3dvcmQ6")
			p, _ := r.ReadString('\n')
			ub, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(u))
			pb, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(p))
			s.mu.Lock()
			s.authLine = "LOGIN " + string(ub) + " " + string(pb)
			s.mu.Unlock()
			w("235 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			s.mu.Lock()
			s.rcpt = strings.TrimSpace(cmd[8:])
			s.mu.Unlock()
			w("250 ok")
		case up == "DATA":
			w("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			s.mu.Lock()
			s.data = b.String()
			s.mu.Unlock()
			w("250 ok")
		case up == "QUIT":
			w("221 bye")
			return
		default:
			w("250 ok")
		}
	}
}

func TestSendPlainWithAuth(t *testing.T) {
	s := newSink(t, false)
	svc := &Service{Host: "127.0.0.1", Port: s.ln.Addr().(*net.TCPAddr).Port, Security: "none",
		Username: "mailer", Password: "smtp-secret", From: "Pastefy <noreply@example.com>"}
	if err := svc.Send("user@example.com", "Your Pastefy password reset code", "Hello ü\n"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// LOGIN first, as the Java mail library prefers it
	if s.authLine != "LOGIN mailer smtp-secret" {
		t.Errorf("auth %q", s.authLine)
	}
	if s.rcpt != "<user@example.com>" {
		t.Errorf("rcpt %q", s.rcpt)
	}
	for _, want := range []string{"Subject: Your Pastefy password reset code", "From: \"Pastefy\" <noreply@example.com>",
		"To: <user@example.com>", "Content-Type: text/plain; charset=UTF-8", "Date: "} {
		if !strings.Contains(s.data, want) {
			t.Errorf("message lacks %q:\n%s", want, s.data)
		}
	}
}

func TestStartTLSRequired(t *testing.T) {
	// starttls must not fall back to plain text when the server doesn't offer STARTTLS
	s := newSink(t, false)
	svc := &Service{Host: "127.0.0.1", Port: s.ln.Addr().(*net.TCPAddr).Port, Security: "starttls",
		Username: "mailer", Password: "smtp-secret", From: "noreply@example.com"}
	err := svc.Send("user@example.com", "s", "b")
	if err == nil {
		t.Fatal("sent without STARTTLS")
	}
	if strings.Contains(err.Error(), "smtp-secret") {
		t.Fatal("error contains the SMTP password")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authLine != "" {
		t.Fatal("credentials sent over plain text")
	}
}
