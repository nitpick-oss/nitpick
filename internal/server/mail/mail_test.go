package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewSMTPRejectsInvalidConfiguration(t *testing.T) {
	cases := map[string]SMTPConfig{
		"missing host":           {From: "nitpick@example.com"},
		"missing from":           {Host: "smtp.example.com"},
		"invalid from":           {Host: "smtp.example.com", From: "not-an-address"},
		"crlf in from":           {Host: "smtp.example.com", From: "a@example.com\r\nBcc: evil@example.com"},
		"unknown tls mode":       {Host: "smtp.example.com", From: "a@example.com", TLS: "bogus"},
		"port out of range":      {Host: "smtp.example.com", Port: 70000, From: "a@example.com"},
		"password over no tls":   {Host: "smtp.example.com", From: "a@example.com", Password: "secret", TLS: TLSNone},
		"whitespace in hostname": {Host: "smtp.example.com bad", From: "a@example.com"},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewSMTP(cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}
}

func TestSMTPSendDeliversPlainAndStartTLSAndImplicitTLS(t *testing.T) {
	cert, pool := selfSignedCert(t)

	for _, mode := range []string{TLSNone, TLSStartTLS, TLSImplicit} {
		t.Run(mode, func(t *testing.T) {
			srv := startFakeSMTP(t, mode, cert)
			host, portStr, err := net.SplitHostPort(srv.addr)
			if err != nil {
				t.Fatal(err)
			}
			var port int
			for _, ch := range portStr {
				port = port*10 + int(ch-'0')
			}
			sender, err := NewSMTP(SMTPConfig{
				Host:      host,
				Port:      port,
				From:      "nitpick <noreply@example.com>",
				TLS:       mode,
				TLSConfig: &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12},
				Timeout:   5 * time.Second,
			})
			if err != nil {
				t.Fatalf("NewSMTP(%s): %v", mode, err)
			}
			msg := InviteMessage("alice@example.com", "https://np.example.com/auth/invite/tok123", []string{"insights"}, time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
			if err := sender.Send(context.Background(), msg); err != nil {
				t.Fatalf("Send(%s): %v", mode, err)
			}
			got := srv.last()
			if got.from != "<noreply@example.com>" {
				t.Errorf("MAIL FROM = %q, want <noreply@example.com>", got.from)
			}
			if got.to != "<alice@example.com>" {
				t.Errorf("RCPT TO = %q, want <alice@example.com>", got.to)
			}
			if !strings.Contains(got.data, "https://np.example.com/auth/invite/tok123") {
				t.Errorf("data missing invite URL: %q", got.data)
			}
			if !strings.Contains(got.data, "Assigned roles: insights") {
				t.Errorf("data missing roles: %q", got.data)
			}
		})
	}
}

func TestSMTPSendRejectsHeaderInjectionInMessage(t *testing.T) {
	sender, err := NewSMTP(SMTPConfig{Host: "127.0.0.1", Port: 25, From: "noreply@example.com", TLS: TLSNone})
	if err != nil {
		t.Fatal(err)
	}
	bad := []Message{
		{To: "a@example.com\r\nBcc: evil@example.com", Subject: "hi", Body: "hello"},
		{To: "a@example.com", Subject: "hi\r\nBcc: evil@example.com", Body: "hello"},
		{To: "not-an-email", Subject: "hi", Body: "hello"},
		{To: "a@example.com", Subject: "hi", Body: ""},
	}
	for _, m := range bad {
		if err := sender.Send(context.Background(), m); err == nil {
			t.Errorf("expected error for invalid message %+v", m)
		}
	}
}

func TestResetMessageIncludesUsernameAndURL(t *testing.T) {
	msg := ResetMessage("bob@example.com", "bob", "https://np.example.com/auth/reset/tok456", time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC))
	if msg.To != "bob@example.com" {
		t.Fatalf("To = %q", msg.To)
	}
	if !strings.Contains(msg.Body, "bob") || !strings.Contains(msg.Body, "https://np.example.com/auth/reset/tok456") {
		t.Fatalf("body missing expected fields: %q", msg.Body)
	}
}

type capturedMail struct {
	from string
	to   string
	data string
}

type fakeSMTP struct {
	addr string
	mu   sync.Mutex
	msg  capturedMail
}

func (f *fakeSMTP) last() capturedMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.msg
}

func startFakeSMTP(t *testing.T, mode string, cert tls.Certificate) *fakeSMTP {
	t.Helper()
	var ln net.Listener
	var err error
	if mode == TLSImplicit {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{addr: ln.Addr().String()}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(c, mode, cert)
		}
	}()
	return f
}

func (f *fakeSMTP) handle(conn net.Conn, mode string, cert tls.Certificate) {
	defer func() { _ = conn.Close() }()
	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	writeLine := func(s string) {
		_, _ = rw.WriteString(s + "\r\n")
		_ = rw.Flush()
	}
	writeLine("220 fake-smtp ready")
	var rec capturedMail
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			if mode == TLSStartTLS {
				writeLine("250-fake-smtp")
				writeLine("250 STARTTLS")
			} else {
				writeLine("250 fake-smtp")
			}
		case upper == "STARTTLS":
			writeLine("220 Go ahead")
			tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			rw = bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		case strings.HasPrefix(upper, "MAIL FROM:"):
			rec.from = strings.TrimSpace(cmd[len("MAIL FROM:"):])
			writeLine("250 ok")
		case strings.HasPrefix(upper, "RCPT TO:"):
			rec.to = strings.TrimSpace(cmd[len("RCPT TO:"):])
			writeLine("250 ok")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var data strings.Builder
			for {
				dl, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimRight(dl, "\r\n") == "." {
					break
				}
				data.WriteString(dl)
			}
			rec.data = data.String()
			f.mu.Lock()
			f.msg = rec
			f.mu.Unlock()
			writeLine("250 queued")
		case upper == "QUIT":
			writeLine("221 bye")
			return
		default:
			writeLine("250 ok")
		}
	}
}

func selfSignedCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}
