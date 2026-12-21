package pve

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOnlyGET(t *testing.T) {
	var hits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	ep := strings.TrimPrefix(srv.URL, "https://")
	info, err := Probe(context.Background(), ep)
	if err != nil {
		t.Fatal(err)
	}
	pin, _ := ParseFingerprint(info.SHA256)
	c, err := New(ep, "root@pam!discoverprod", "5a1d3e2c-7b4f-4c1a-9e8d-0f6b2a3c4d5e", pin)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, _ := http.NewRequest(m, srv.URL+"/api2/json/nodes", nil)
		if _, err := c.http.Do(req); !errors.Is(err, ErrNotGET) {
			t.Fatalf("%s was not refused: %v", m, err)
		}
	}
	if hits != 0 {
		t.Fatalf("%d requests reached the server", hits)
	}
}

func TestPinnedCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"data":{}}`)) }))
	defer srv.Close()
	ep := strings.TrimPrefix(srv.URL, "https://")
	wrong := make([]byte, 32)
	c, _ := New(ep, "root@pam!discoverprod", "5a1d3e2c-7b4f-4c1a-9e8d-0f6b2a3c4d5e", wrong)
	err := c.Get(context.Background(), "/version", nil, nil)
	var ne *NetError
	if !errors.As(err, &ne) || ne.Kind != "cert_changed" {
		t.Fatalf("a different certificate was accepted: %v", err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error carries the address: %v", err)
	}
}

func TestEndpointsAndTokens(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.5": "10.0.0.5:8006", "pve1:8007": "pve1:8007", "https://pve1.example.com:8006/#v1": "pve1.example.com:8006",
		"[fd00::5]": "[fd00::5]:8006", "fd00::5": "[fd00::5]:8006",
	} {
		got, err := NormaliseEndpoint(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "a b", "user@host"} {
		if _, err := NormaliseEndpoint(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if ValidToken("root@pam!discoverprod", "not-a-uuid") == nil || ValidToken("root!x", "5a1d3e2c-7b4f-4c1a-9e8d-0f6b2a3c4d5e") == nil {
		t.Fatal("bad tokens accepted")
	}
	fp := "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89"
	b, err := ParseFingerprint(strings.ToLower(strings.ReplaceAll(fp, ":", "")))
	if err != nil || FormatFingerprint(b) != fp {
		t.Fatalf("fingerprint round trip: %v", err)
	}
}
