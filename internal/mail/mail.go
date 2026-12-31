// Package mail sends password reset emails over SMTP (SMTP_* settings).
package mail

import (
	"crypto/tls"
	"errors"
	"strings"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

// Service sends plain-text mail over SMTP. It is enabled when SMTP_HOST and SMTP_FROM are set.
// SMTP_SECURITY: starttls (default, port 587), ssl (implicit TLS, port 465) or none (local relays only).
type Service struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	Security string
}

// ErrNotConfigured is returned by Send when SMTP isn't set up.
var ErrNotConfigured = errors.New("SMTP is not configured")

// New reads the SMTP settings.
func New(cfg *config.Config) *Service {
	security := strings.ToLower(cfg.Get("smtp.security", "starttls"))
	port := 587
	if security == "ssl" {
		port = 465
	}
	return &Service{
		Host:     cfg.Get("smtp.host", ""),
		Security: security,
		Port:     cfg.Int("smtp.port", port),
		Username: cfg.Get("smtp.username", ""),
		Password: cfg.Get("smtp.password", ""),
		From:     cfg.Get("smtp.from", ""),
	}
}

// Enabled reports whether SMTP_HOST and SMTP_FROM are set.
func (s *Service) Enabled() bool {
	return strings.TrimSpace(s.Host) != "" && strings.TrimSpace(s.From) != ""
}

// Send sends a plain-text UTF-8 message.
func (s *Service) Send(to, subject, body string) error {
	if !s.Enabled() {
		return ErrNotConfigured
	}
	opts := []gomail.Option{
		gomail.WithPort(s.Port),
		gomail.WithTimeout(10 * time.Second),
		// The certificate must match the host name
		gomail.WithTLSConfig(&tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}),
	}
	plain := false
	switch s.Security {
	case "ssl":
		opts = append(opts, gomail.WithSSL())
	case "none":
		plain = true
		opts = append(opts, gomail.WithTLSPolicy(gomail.NoTLS))
	default:
		opts = append(opts, gomail.WithTLSPolicy(gomail.TLSMandatory))
	}
	if strings.TrimSpace(s.Username) != "" {
		// The mechanisms the Java server's mail library tried, in its order (LOGIN, then PLAIN). With
		// SMTP_SECURITY=none they go over the unencrypted connection, as there.
		mechs := []gomail.SMTPAuthType{gomail.SMTPAuthLogin, gomail.SMTPAuthPlain}
		if plain {
			mechs = []gomail.SMTPAuthType{gomail.SMTPAuthLoginNoEnc, gomail.SMTPAuthPlainNoEnc}
		}
		opts = append(opts, gomail.WithOpportunisticSMTPAuth(mechs...),
			gomail.WithUsername(s.Username), gomail.WithPassword(s.Password))
	}
	client, err := gomail.NewClient(s.Host, opts...)
	if err != nil {
		return err
	}

	msg := gomail.NewMsg()
	if err := msg.From(s.From); err != nil {
		return err
	}
	if err := msg.To(to); err != nil {
		return err
	}
	msg.Subject(subject)
	msg.SetDate()
	msg.SetBodyString(gomail.TypeTextPlain, body)
	return client.DialAndSend(msg)
}
