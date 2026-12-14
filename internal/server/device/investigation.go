package device

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server/gateway"
)

const (
	// InvestigationComponent is the name of the grant that asks Investigation for an
	// ingest key. It is not a token this server makes, so it is not in Options.Grants.
	InvestigationComponent = "investigation"

	investigationTimeout = 5 * time.Second
	// investigationMaxReply bounds what is read back. A key reply is a few hundred
	// bytes, and a reply that fills this is not one.
	investigationMaxReply = 16 << 10
	maxIssuerKeyFile      = 4 << 10
)

// Investigation is where a sign-in gets an ingest key for the machine.
type Investigation struct {
	// URL is the base address of Investigation: https, or http for a loopback host.
	URL string
	// IssuerKeyFile holds the key that may issue child keys. It is read on every use,
	// so replacing the file rotates the key without a restart.
	IssuerKeyFile string
}

// ValidateInvestigationURL returns raw in the form it is used: no trailing slash, no
// credentials, query or fragment. Plain http is allowed only for a loopback host,
// because the issuer key travels in the request.
func ValidateInvestigationURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("device: investigation.url must be an address such as https://investigation.example.com")
	}
	switch {
	case u.Scheme == "http" && !loopbackHost(u.Hostname()):
		return "", errors.New("device: investigation.url is plain http to a remote host, which would send the issuer key in the clear; use https")
	case u.Scheme != "http" && u.Scheme != "https":
		return "", errors.New("device: investigation.url must start with https://")
	case u.User != nil:
		return "", errors.New("device: investigation.url must not carry a user name or password")
	case u.RawQuery != "" || u.Fragment != "":
		return "", errors.New("device: investigation.url must not have a query or a fragment")
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// readIssuerKey reads the issuer key, trimmed. The error names the path and never the
// contents. A file other accounts can read is refused, since the key can mint keys. The
// permission check does not apply on Windows, which has no such mode bits.
func readIssuerKey(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open the investigation issuer key file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat the investigation issuer key file: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o007 != 0 {
		return "", fmt.Errorf("%s can be read by every account on this machine (mode %v); run chmod 600 on it", path, info.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, maxIssuerKeyFile+1))
	if err != nil {
		return "", fmt.Errorf("read the investigation issuer key file %s: %w", path, err)
	}
	if len(data) > maxIssuerKeyFile {
		return "", fmt.Errorf("%s is larger than %d bytes, so it is not an issuer key", path, maxIssuerKeyFile)
	}
	key := strings.TrimSpace(string(data))
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return "", fmt.Errorf("%s must hold one key and nothing else", path)
	}
	return key, nil
}

// CheckInvestigation is the startup check: the address is acceptable and the key file
// can be read now. A grant that could never work would start, answer, and hand out
// nothing.
func CheckInvestigation(i Investigation) (string, error) {
	u, err := ValidateInvestigationURL(i.URL)
	if err != nil {
		return "", err
	}
	if i.IssuerKeyFile == "" {
		return "", errors.New("device: investigation.issuer_key_file is required")
	}
	if _, err := readIssuerKey(i.IssuerKeyFile); err != nil {
		return "", fmt.Errorf("device: %w", err)
	}
	return u, nil
}

// newInvestigationClient never follows a redirect, because one would carry the issuer
// key to a host the administrator did not choose. Unless the host is literally
// loopback it refuses to connect to a private address, so a name that resolved to a
// public address when it was configured cannot later be turned on the network inside.
func newInvestigationClient(host string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	if !loopbackHost(host) {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			h, _, err := net.SplitHostPort(address)
			if err != nil {
				return errors.New("the address is not host and port")
			}
			if ip := net.ParseIP(h); ip == nil || gateway.PrivateIP(ip) {
				return errors.New("the investigation address is private, and its host is not loopback")
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			DisableKeepAlives:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type investigationRequest struct {
	Name          string   `json:"name"`
	ExpiresInDays int      `json:"expires_in_days"`
	Scopes        []string `json:"scopes"`
}

type investigationReply struct {
	Key       string     `json:"key"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// errInvestigation carries a fixed reason tag and a status code, and no more. Neither
// the body of a reply nor the error that caused the failure is kept, because a refusal
// may echo what was sent and a path error names the key file.
type errInvestigation struct {
	reason string
	status int
}

func (e errInvestigation) Error() string {
	return fmt.Sprintf("investigation: %s (status %d)", e.reason, e.status)
}

// issueInvestigationKey asks Investigation for one ingest key.
func (c *Component) issueInvestigationKey(ctx context.Context, name string) (investigationReply, error) {
	var none investigationReply
	issuer, err := readIssuerKey(c.inv.IssuerKeyFile)
	if err != nil {
		return none, errInvestigation{reason: "key file"}
	}
	body, _ := json.Marshal(investigationRequest{Name: name, ExpiresInDays: c.days, Scopes: []string{"ingest"}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.inv.URL+"/v1/keys", bytes.NewReader(body))
	if err != nil {
		return none, errInvestigation{reason: "request"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+issuer)
	resp, err := c.invClient.Do(req)
	if err != nil {
		return none, errInvestigation{reason: "transport"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return none, errInvestigation{reason: "status", status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, investigationMaxReply+1))
	if err != nil || len(raw) > investigationMaxReply {
		return none, errInvestigation{reason: "reply size", status: resp.StatusCode}
	}
	var out investigationReply
	if err := json.Unmarshal(raw, &out); err != nil || out.Key == "" {
		return none, errInvestigation{reason: "reply shape", status: resp.StatusCode}
	}
	return out, nil
}
