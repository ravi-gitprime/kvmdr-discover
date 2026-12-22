// Package vmware reads a vCenter Server (or one ESXi host) through a read only
// user, for Discover for Migrator. It only ever sends the read calls listed in
// allowed: no task, snapshot or change call can leave this package.
package vmware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
)

// ErrCertChanged means the server presented another certificate than the one trusted.
var ErrCertChanged = pve.ErrCertChanged

// allowed is every SOAP method Discover may send. All of them read; the view
// and the session belong to Discover's own login and go when it signs out.
var allowed = map[string]bool{
	"RetrieveServiceContent":       true,
	"Login":                        true,
	"Logout":                       true,
	"RetrieveProperties":           true,
	"RetrievePropertiesEx":         true,
	"ContinueRetrievePropertiesEx": true,
	"CancelRetrievePropertiesEx":   true,
	"CreateContainerView":          true,
	"DestroyView":                  true,
	"QueryPerf":                    true,
	"QueryAvailablePerfMetric":     true,
	"QueryPerfProviderSummary":     true,
	"QueryPerfCounter":             true,
	"HasPrivilegeOnEntities":       true,
	"FetchUserPrivilegeOnEntities": true,
}

var bodyMethod = regexp.MustCompile(`<(?:[A-Za-z0-9_]+:)?Body[^>]*>\s*<(?:[A-Za-z0-9_]+:)?([A-Za-z0-9_]+)`)

// ErrNotAllowed is returned for any SOAP call outside the read list.
var ErrNotAllowed = errors.New("call not allowed: Discover only reads")

// readOnly refuses any request whose SOAP method is not in allowed.
type readOnly struct{ next http.RoundTripper }

func (g readOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || r.Body == nil {
		return nil, ErrNotAllowed
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	m := bodyMethod.FindSubmatch(b)
	if m == nil || !allowed[string(m[1])] {
		return nil, ErrNotAllowed
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	return g.next.RoundTrip(r)
}

// MethodAllowed reports whether a SOAP method is on the read list (for tests).
func MethodAllowed(m string) bool { return allowed[m] }

// Conn is a signed in read only connection.
type Conn struct {
	VC  *vim25.Client
	sm  *session.Manager
	end func()
}

// Close signs out.
func (c *Conn) Close() {
	if c == nil || c.end == nil {
		return
	}
	c.end()
	c.end = nil
}

// Dial signs in to the vCenter at endpoint (host:port) with the certificate
// pinned to pin (a SHA-256 of the certificate). With pin nil the certificate
// must verify against the system roots.
func Dial(ctx context.Context, endpoint, user, password string, pin []byte) (*Conn, error) {
	if user == "" || password == "" {
		return nil, errors.New("user and password are needed")
	}
	u := &url.URL{Scheme: "https", Host: endpoint, Path: "/sdk"}
	sc := soap.NewClient(u, pin != nil)
	t := sc.DefaultTransport()
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if pin != nil {
		want := append([]byte(nil), pin...)
		cfg.InsecureSkipVerify = true // replaced by the exact pin check below
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no certificate presented")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if !bytes.Equal(sum[:], want) {
				return ErrCertChanged
			}
			return nil
		}
	}
	t.TLSClientConfig = cfg
	t.Proxy = nil // talk to vCenter directly
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}, Config: cfg}
	t.DialTLSContext = d.DialContext
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ResponseHeaderTimeout = 120 * time.Second
	sc.Client.Transport = readOnly{next: t}
	sc.Client.Timeout = 180 * time.Second

	vc, err := vim25.NewClient(ctx, sc)
	if err != nil {
		return nil, wrapNet(err)
	}
	sm := session.NewManager(vc)
	if err := sm.Login(ctx, url.UserPassword(user, password)); err != nil {
		if isAuth(err) {
			return nil, ErrAuth
		}
		return nil, wrapNet(err)
	}
	c := &Conn{VC: vc, sm: sm}
	c.end = func() {
		lctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = sm.Logout(lctx)
	}
	return c, nil
}

// ErrAuth is a wrong user name or password.
var ErrAuth = errors.New("vCenter refused the user name or password")

var authText = regexp.MustCompile(`(?i)InvalidLogin|incorrect user name or password|login failure|Cannot complete login`)

func isAuth(err error) bool {
	if soap.IsSoapFault(err) {
		if f := soap.ToSoapFault(err); f != nil {
			if _, ok := f.VimFault().(types.InvalidLogin); ok {
				return true
			}
			if authText.MatchString(f.String) {
				return true
			}
		}
	}
	return authText.MatchString(err.Error())
}

func wrapNet(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return pve.AsNetError("/sdk", err)
}
