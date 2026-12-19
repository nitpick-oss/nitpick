// Package mail sends transactional emails such as account invites and password
// reset links over SMTP.
package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// TLS modes for SMTP connections.
const (
	TLSStartTLS = "starttls"
	TLSImplicit = "tls"
	TLSNone     = "none"
)

const defaultTimeout = 15 * time.Second

// Message is one plain-text email to deliver.
type Message struct {
	To      string
	Subject string
	Body    string
}

// Sender delivers an email message.
type Sender interface {
	Send(ctx context.Context, msg Message) error
}

// SMTPConfig holds connection and sender settings for an SMTP relay.
type SMTPConfig struct {
	Host      string
	Port      int
	Username  string
	Password  string
	From      string
	TLS       string
	Timeout   time.Duration
	TLSConfig *tls.Config
	LocalName string
}

// SMTP sends email through an SMTP server. Construct one with NewSMTP.
type SMTP struct {
	cfg      SMTPConfig
	fromAddr string
	fromHdr  string
	timeout  time.Duration
}

// NewSMTP validates cfg and builds an SMTP sender.
func NewSMTP(cfg SMTPConfig) (*SMTP, error) {
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.From = strings.TrimSpace(cfg.From)
	cfg.TLS = strings.ToLower(strings.TrimSpace(cfg.TLS))
	if cfg.TLS == "" {
		cfg.TLS = TLSStartTLS
	}
	if cfg.Host == "" || hasHeaderUnsafe(cfg.Host) || strings.ContainsAny(cfg.Host, " \t") {
		return nil, errors.New("mail: host is required")
	}
	switch cfg.TLS {
	case TLSStartTLS, TLSImplicit, TLSNone:
	default:
		return nil, fmt.Errorf("mail: tls must be %q, %q, or %q", TLSStartTLS, TLSImplicit, TLSNone)
	}
	if cfg.Port == 0 {
		if cfg.TLS == TLSImplicit {
			cfg.Port = 465
		} else {
			cfg.Port = 587
		}
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("mail: port must be between 1 and 65535")
	}
	if cfg.From == "" || hasHeaderUnsafe(cfg.From) {
		return nil, errors.New("mail: from address is required")
	}
	parsed, err := netmail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mail: from address: %w", err)
	}
	if cfg.TLS == TLSNone && (cfg.Username != "" || cfg.Password != "") && !isLoopbackHost(cfg.Host) {
		return nil, errors.New("mail: credentials cannot be sent over unencrypted smtp; use starttls or tls")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &SMTP{
		cfg:      cfg,
		fromAddr: parsed.Address,
		fromHdr:  parsed.String(),
		timeout:  timeout,
	}, nil
}

// Send delivers msg to its recipient over SMTP.
func (s *SMTP) Send(ctx context.Context, msg Message) error {
	to := strings.TrimSpace(msg.To)
	subject := strings.TrimSpace(msg.Subject)
	if to == "" || hasHeaderUnsafe(to) {
		return errors.New("mail: recipient address is invalid")
	}
	parsedTo, err := netmail.ParseAddress(to)
	if err != nil {
		return fmt.Errorf("mail: recipient address: %w", err)
	}
	if subject == "" || hasHeaderUnsafe(subject) {
		return errors.New("mail: subject is invalid")
	}
	if msg.Body == "" {
		return errors.New("mail: body is required")
	}

	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	tlsCfg := s.tlsConfig()

	var conn net.Conn
	dialer := &net.Dialer{Timeout: s.timeout}
	if s.cfg.TLS == TLSImplicit {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("mail: dial %s: %w", addr, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stopCancel()

	client, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("mail: smtp handshake: %w", err)
	}
	defer func() { _ = client.Close() }()

	if s.cfg.LocalName != "" {
		if err := client.Hello(s.cfg.LocalName); err != nil {
			return fmt.Errorf("mail: hello: %w", err)
		}
	}
	if s.cfg.TLS == TLSStartTLS {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return errors.New("mail: server does not advertise STARTTLS")
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("mail: starttls: %w", err)
		}
	}
	if s.cfg.Username != "" || s.cfg.Password != "" {
		auth := smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("mail: authenticate: %w", err)
		}
	}
	if err := client.Mail(s.fromAddr); err != nil {
		return fmt.Errorf("mail: mail from: %w", err)
	}
	if err := client.Rcpt(parsedTo.Address); err != nil {
		return fmt.Errorf("mail: rcpt to: %w", err)
	}
	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("mail: data: %w", err)
	}
	raw := formatMessage(s.fromHdr, parsedTo.String(), subject, msg.Body)
	if _, err := wc.Write([]byte(raw)); err != nil {
		_ = wc.Close()
		return fmt.Errorf("mail: write body: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("mail: finish data: %w", err)
	}
	// Once DATA is accepted by the server, a dropped connection during QUIT
	// must not report delivery failure to the caller.
	_ = client.Quit()
	return nil
}

func (s *SMTP) tlsConfig() *tls.Config {
	if s.cfg.TLSConfig != nil {
		c := s.cfg.TLSConfig.Clone()
		if c.ServerName == "" {
			c.ServerName = s.cfg.Host
		}
		return c
	}
	return &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}
}

func formatMessage(from, to, subject, body string) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.ReplaceAll(normalized, "\n", "\r\n")
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + subject + "\r\n")
	b.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(normalized)
	if !strings.HasSuffix(normalized, "\r\n") {
		b.WriteString("\r\n")
	}
	return b.String()
}

func hasHeaderUnsafe(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// InviteMessage builds the plain-text invitation email for a single-use invite link.
func InviteMessage(to, inviteURL string, roles []string, expiresAt time.Time) Message {
	var b strings.Builder
	b.WriteString("You have been invited to join nitpick.\n\n")
	b.WriteString("Open this single-use link to set up your account:\n")
	b.WriteString(inviteURL + "\n\n")
	if len(roles) > 0 {
		b.WriteString("Assigned roles: " + strings.Join(roles, ", ") + "\n")
	}
	b.WriteString("This link expires on " + expiresAt.UTC().Format(time.RFC1123) + ".\n")
	return Message{
		To:      to,
		Subject: "You are invited to nitpick",
		Body:    b.String(),
	}
}

// ResetMessage builds the plain-text password reset email for a single-use reset link.
func ResetMessage(to, username, resetURL string, expiresAt time.Time) Message {
	var b strings.Builder
	fmt.Fprintf(&b, "A password reset was requested for your nitpick account (%s).\n\n", username)
	b.WriteString("Open this single-use link to choose a new password:\n")
	b.WriteString(resetURL + "\n\n")
	b.WriteString("This link expires on " + expiresAt.UTC().Format(time.RFC1123) + ".\n")
	b.WriteString("If you did not expect this message, you can ignore it.\n")
	return Message{
		To:      to,
		Subject: "Reset your nitpick password",
		Body:    b.String(),
	}
}
