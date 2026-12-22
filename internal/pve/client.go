// Package pve is a read only client for the Proxmox VE API.
//
// Every request it can make is an HTTP GET. The transport refuses any other
// method, so nothing in this program can change a Proxmox cluster, whatever
// rights the API token has.
package pve

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// ErrNotGET is returned if anything tries to send a request that is not a GET.
var ErrNotGET = errors.New("pve: only GET requests are allowed")

// ErrCertChanged means the node presented a certificate other than the pinned one.
var ErrCertChanged = errors.New("certificate is not the one that was trusted")

// NetError is a connection failure. Its text never carries addresses, so it is
// safe to show in the report.
type NetError struct {
	Path string
	Kind string // timeout, refused, unreachable, dns, tls, cert_changed, cancelled, other
	err  error
}

func (e *NetError) Error() string { return e.Path + ": " + kindText[e.Kind] }
func (e *NetError) Unwrap() error { return e.err }

var kindText = map[string]string{
	"timeout":      "timed out",
	"refused":      "connection refused",
	"unreachable":  "host unreachable",
	"dns":          "name not found",
	"tls":          "TLS handshake failed",
	"cert_changed": "certificate is not the one that was trusted",
	"cancelled":    "cancelled",
	"other":        "connection failed",
}

// AsNetError wraps a transport error as a NetError, if it is one, so other
// readers (the vCenter one) report connection failures the same way.
func AsNetError(path string, err error) error {
	if k := netKind(err); k != "other" || isTransport(err) {
		return &NetError{Path: path, Kind: k, err: err}
	}
	return err
}

func isTransport(err error) bool {
	var ne net.Error
	var oe *net.OpError
	return errors.As(err, &ne) || errors.As(err, &oe)
}

// netKind sorts a dial or transport error into a kind.
func netKind(err error) string {
	var ne net.Error
	var dns *net.DNSError
	var rh tls.RecordHeaderError
	switch {
	case errors.Is(err, ErrCertChanged):
		return "cert_changed"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dns):
		return "dns"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	case errors.As(err, &rh), strings.Contains(err.Error(), "tls:"):
		return "tls"
	}
	return "other"
}

// getOnly wraps a transport and refuses every method except GET.
type getOnly struct{ next http.RoundTripper }

func (g getOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return nil, ErrNotGET
	}
	return g.next.RoundTrip(r)
}

// tokenRe matches a Proxmox API token id: user@realm!tokenname
var tokenRe = regexp.MustCompile(`^[A-Za-z0-9._\-]+@[A-Za-z0-9._\-]+![A-Za-z][A-Za-z0-9._\-]*$`)
var secretRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidToken checks the token id and secret look like Proxmox API tokens.
func ValidToken(id, secret string) error {
	if !tokenRe.MatchString(id) {
		return fmt.Errorf("token id must look like user@realm!name")
	}
	if !secretRe.MatchString(secret) {
		return fmt.Errorf("token secret must be the UUID Proxmox showed when the token was created")
	}
	return nil
}

// NormaliseEndpoint turns "10.0.0.5", "pve1:8006" or "https://pve1:8006/" into "pve1:8006".
func NormaliseEndpoint(in string) (string, error) {
	s := strings.TrimSpace(in)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimRight(s, "/")
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return "", fmt.Errorf("address is empty")
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		host, port = s, "8006"
		if strings.Count(s, ":") > 1 && !strings.HasPrefix(s, "[") { // bare IPv6
			host = s
		}
	}
	host = strings.Trim(host, "[]")
	if host == "" || strings.ContainsAny(host, " @/?#") {
		return "", fmt.Errorf("address %q is not valid", in)
	}
	return net.JoinHostPort(host, port), nil
}

// CertInfo describes the TLS certificate a Proxmox node presented.
type CertInfo struct {
	SHA256   string // colon separated, upper case
	Subject  string
	Issuer   string
	NotAfter time.Time
	Trusted  bool // verified against the system roots (always false in a minimal image)
}

// FormatFingerprint renders a SHA-256 digest the way Proxmox shows it.
func FormatFingerprint(sum []byte) string {
	h := strings.ToUpper(hex.EncodeToString(sum))
	var b strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

// ParseFingerprint accepts AB:CD..., abcd... or AB CD ... and returns the raw digest.
func ParseFingerprint(s string) ([]byte, error) {
	r := strings.NewReplacer(":", "", " ", "", "-", "")
	h := strings.ToLower(r.Replace(strings.TrimSpace(s)))
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != sha256.Size {
		return nil, fmt.Errorf("fingerprint must be a SHA-256 value (64 hex characters)")
	}
	return b, nil
}

// Probe connects to the endpoint and reports the certificate it presents,
// without sending any request.
func Probe(ctx context.Context, endpoint string) (CertInfo, error) {
	var info CertInfo
	d := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", endpoint, &tls.Config{
		InsecureSkipVerify: true, // we only read the certificate here; trust is decided by the user
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		return info, &NetError{Path: "/", Kind: netKind(err), err: err}
	}
	defer conn.Close()
	st := conn.ConnectionState()
	if len(st.PeerCertificates) == 0 {
		return info, fmt.Errorf("%s presented no certificate", endpoint)
	}
	leaf := st.PeerCertificates[0]
	sum := sha256.Sum256(leaf.Raw)
	info.SHA256 = FormatFingerprint(sum[:])
	info.Subject = leaf.Subject.String()
	info.Issuer = leaf.Issuer.String()
	info.NotAfter = leaf.NotAfter
	host, _, _ := net.SplitHostPort(endpoint)
	if roots, err := x509.SystemCertPool(); err == nil && roots != nil {
		inter := x509.NewCertPool()
		for _, c := range st.PeerCertificates[1:] {
			inter.AddCert(c)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: host}); err == nil {
			info.Trusted = true
		}
	}
	return info, nil
}

// Client talks to one Proxmox VE cluster (any node answers for the whole cluster).
type Client struct {
	base   string
	auth   string
	http   *http.Client
	ReqLog func(path string, status int, d time.Duration) // optional, never sees the token
}

// New builds a client pinned to the given certificate fingerprint. If pin is nil
// the certificate must verify against the system roots.
func New(endpoint, tokenID, secret string, pin []byte) (*Client, error) {
	if err := ValidToken(tokenID, secret); err != nil {
		return nil, err
	}
	tcfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if pin != nil {
		want := append([]byte(nil), pin...)
		tcfg.InsecureSkipVerify = true // replaced by the exact pin check below
		tcfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no certificate presented")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if !equal(sum[:], want) {
				return ErrCertChanged
			}
			return nil
		}
	}
	tr := &http.Transport{
		Proxy:                 nil, // never use a proxy: talk to the cluster directly
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tcfg,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     false,
	}
	return &Client{
		base: "https://" + endpoint + "/api2/json",
		auth: "PVEAPIToken=" + tokenID + "=" + secret,
		http: &http.Client{
			Transport: getOnly{next: tr},
			Timeout:   90 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are not followed")
			},
		},
	}, nil
}

func equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

// APIError is a non 2xx answer from Proxmox.
type APIError struct {
	Status int
	Path   string
	Msg    string
}

func (e *APIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("%s: HTTP %d: %s", e.Path, e.Status, e.Msg)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Path, e.Status)
}

// IsForbidden reports whether err means the token was refused or lacks a right.
func IsForbidden(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403)
}

// IsUnauthorized reports a 401: Proxmox did not accept the token ID and secret.
func IsUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == 401
}

// IsDenied reports a 403: the token signed in but lacks a right.
func IsDenied(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == 403
}

// Get reads path (relative to /api2/json) into out, which receives the "data" member.
func (c *Client) Get(ctx context.Context, path string, q url.Values, out any) error {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return &NetError{Path: path, Kind: netKind(err), err: scrub(err)}
	}
	defer resp.Body.Close()
	if c.ReqLog != nil {
		c.ReqLog(path, resp.StatusCode, time.Since(start))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(resp.Status)
		var e struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &e) == nil && e.Message != "" {
			msg = strings.TrimSpace(e.Message)
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Status: resp.StatusCode, Path: path, Msg: msg}
	}
	if out == nil {
		return nil
	}
	var wrap struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return fmt.Errorf("%s: unexpected answer: %w", path, err)
	}
	if len(wrap.Data) == 0 || string(wrap.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(wrap.Data, out); err != nil {
		return fmt.Errorf("%s: unexpected data: %w", path, err)
	}
	return nil
}

// scrub removes anything that could carry the Authorization header from errors.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
