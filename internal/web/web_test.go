package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/mockpve"
)

const code = "ABCD EFGH JKMN"

type tc struct {
	t   *testing.T
	srv *httptest.Server
	c   *http.Client
}

func newTC(t *testing.T) *tc {
	app := New(Config{Version: "test", AccessCode: code})
	srv := httptest.NewTLSServer(app.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	c := srv.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &tc{t: t, srv: srv, c: c}
}

func (x *tc) get(path string) (*http.Response, string) {
	x.t.Helper()
	r, err := x.c.Get(x.srv.URL + path)
	if err != nil {
		x.t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return r, string(b)
}

func (x *tc) post(path string, v url.Values, hdr ...string) (*http.Response, []byte) {
	x.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, x.srv.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	r, err := x.c.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return r, b
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([0-9a-f]{64})"`)

func (x *tc) csrf() string {
	x.t.Helper()
	_, body := x.get("/")
	m := csrfRe.FindStringSubmatch(body)
	if m == nil {
		x.t.Fatalf("no csrf token on the page")
	}
	return m[1]
}

func (x *tc) login() {
	x.t.Helper()
	r, _ := x.post("/login", url.Values{"code": {"abcd-efgh-jkmn"}, "lang": {"en"}})
	if r.StatusCode != http.StatusSeeOther {
		x.t.Fatalf("sign in: %d", r.StatusCode)
	}
}

func TestSignInAndHeaders(t *testing.T) {
	x := newTC(t)
	r, _ := x.get("/")
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/login" {
		t.Fatalf("not signed in: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	r, body := x.get("/login")
	if !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self'") || r.Header.Get("X-Frame-Options") != "DENY" ||
		r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("security headers missing: %v", r.Header)
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, " style=") || strings.Contains(body, "onclick") {
		t.Fatal("inline code or style in a page")
	}
	r, _ = x.post("/login", url.Values{"code": {"WRONG CODE 12"}})
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong code: %d", r.StatusCode)
	}
	x.login()
	var cookie *http.Cookie
	u, _ := url.Parse(x.srv.URL)
	for _, c := range x.c.Jar.Cookies(u) {
		if c.Name == cookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no session cookie")
	}
	r, _ = x.get("/")
	if r.StatusCode != 200 {
		t.Fatalf("overview: %d", r.StatusCode)
	}
}

func TestCookieFlags(t *testing.T) {
	x := newTC(t)
	r, _ := x.post("/login", url.Values{"code": {code}})
	sc := r.Header.Get("Set-Cookie")
	for _, want := range []string{"__Host-kd=", "Path=/", "HttpOnly", "Secure", "SameSite=Strict"} {
		if !strings.Contains(sc, want) {
			t.Fatalf("cookie %q lacks %s", sc, want)
		}
	}
}

func TestSignInLimit(t *testing.T) {
	x := newTC(t)
	for i := 0; i < 5; i++ {
		x.post("/login", url.Values{"code": {"NOPE NOPE NOPE"}})
	}
	r, _ := x.post("/login", url.Values{"code": {code}})
	if r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("sixth try within a minute: %d", r.StatusCode)
	}
}

func TestCSRFAndCrossSite(t *testing.T) {
	x := newTC(t)
	x.login()
	r, _ := x.post("/questions", url.Values{"company": {"Evil"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("no token: %d", r.StatusCode)
	}
	_, body := x.get("/questions")
	if strings.Contains(body, "Evil") {
		t.Fatal("a form without the token changed the answers")
	}
	tok := x.csrf()
	r, _ = x.post("/questions", url.Values{"csrf": {tok}, "company": {"Evil"}}, "Sec-Fetch-Site", "cross-site")
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross site: %d", r.StatusCode)
	}
	r, _ = x.post("/questions", url.Values{"csrf": {tok}, "company": {"Evil"}}, "Origin", "https://attacker.example")
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", r.StatusCode)
	}
	r, _ = x.post("/lang", url.Values{"csrf": {tok}, "lang": {"ja"}, "back": {"//attacker.example/x"}})
	if loc := r.Header.Get("Location"); loc != "/" {
		t.Fatalf("open redirect: %q", loc)
	}
}

func TestFullFlow(t *testing.T) {
	prod := mockpve.Start(mockpve.Production())
	defer prod.Close()
	dr := mockpve.Start(mockpve.DRSite())
	defer dr.Close()

	x := newTC(t)
	x.login()
	tok := x.csrf()

	add := func(label, role string, s *mockpve.Server) string {
		r, body := x.post("/clusters/new", url.Values{"csrf": {tok}, "label": {label}, "role": {role}, "address": {s.Endpoint()},
			"token_id": {s.TokenID()}, "secret": {s.Secret()}})
		if r.StatusCode != http.StatusSeeOther {
			t.Fatalf("add %s: %d %s", label, r.StatusCode, body)
		}
		trust := r.Header.Get("Location")
		_, page := x.get(trust)
		if !strings.Contains(page, "SHA-256") {
			t.Fatal("trust page has no fingerprint")
		}
		if strings.Contains(page, s.Secret()) {
			t.Fatal("the token secret is on a page")
		}
		r, _ = x.post(trust, url.Values{"csrf": {tok}})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("trust without the box ticked: %d", r.StatusCode)
		}
		r, _ = x.post(trust, url.Values{"csrf": {tok}, "match": {"yes"}})
		if r.StatusCode != http.StatusSeeOther {
			t.Fatalf("trust: %d", r.StatusCode)
		}
		loc := r.Header.Get("Location")
		for i := 0; i < 200; i++ {
			_, js := x.get(loc + "/progress")
			var p struct{ Status string }
			_ = json.Unmarshal([]byte(js), &p)
			if p.Status == "done" {
				return loc
			}
			if p.Status == "failed" {
				_, page := x.get(loc)
				t.Fatalf("read failed: %s", page)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("read did not finish")
		return ""
	}
	add("Head office", "production", prod)
	add("Osaka DR", "dr", dr)

	// the same cluster again is refused
	r, _ := x.post("/clusters/new", url.Values{"csrf": {tok}, "label": {"Again"}, "role": {"production"}, "address": {prod.Endpoint()},
		"token_id": {prod.TokenID()}, "secret": {prod.Secret()}})
	r, _ = x.post(r.Header.Get("Location"), url.Values{"csrf": {tok}, "match": {"yes"}})
	dup := r.Header.Get("Location")
	for i := 0; i < 200; i++ {
		_, js := x.get(dup + "/progress")
		if strings.Contains(js, `"failed"`) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, page := x.get(dup)
	if !strings.Contains(page, "already added as Head office") {
		t.Fatalf("duplicate not caught")
	}
	x.post(dup+"/remove", url.Values{"csrf": {tok}})

	// untick one guest, set a tier and a group
	_, gp := x.get("/guests")
	keys := regexp.MustCompile(`name="g" value="([^"]+)"`).FindAllStringSubmatch(gp, -1)
	if len(keys) < 60 {
		t.Fatalf("guests listed: %d", len(keys))
	}
	form := url.Values{"csrf": {tok}}
	for i, k := range keys {
		form.Add("g", k[1])
		if i > 0 {
			form.Set("p_"+k[1], "1")
		}
		form.Set("t_"+k[1], "1")
		form.Set("grp_"+k[1], "core")
	}
	x.post("/guests", form)
	_, gp = x.get("/guests")
	if !strings.Contains(gp, fmt64(len(keys)-1)+" of "+fmt64(len(keys))+" guests chosen") {
		t.Fatal("guest choices not saved")
	}

	_, rp := x.get("/report")
	if !strings.Contains(rp, "Fill in the company") || !strings.Contains(rp, "disabled") {
		t.Fatal("report page should ask for the company first")
	}
	x.post("/questions", url.Values{"csrf": {tok}, "company": {"Contoso"}, "email": {"it@contoso.example"}, "monthly": {"6"}, "link": {"1000"}})
	r, pdf := x.post("/report", url.Values{"csrf": {tok}, "action": {"pdf"}, "mode": {"cluster"}, "basis": {"used"}, "rep_lang": {"ko"}})
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Fatalf("pdf: %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	if !strings.Contains(r.Header.Get("Content-Disposition"), "KVMDR_Discover_Contoso_") {
		t.Fatalf("file name: %s", r.Header.Get("Content-Disposition"))
	}
	if prod.Bad.Load() != 0 || dr.Bad.Load() != 0 {
		t.Fatal("a request other than GET reached Proxmox")
	}

	// wipe signs out and forgets everything
	x.post("/wipe", url.Values{"csrf": {tok}})
	r, _ = x.get("/")
	if r.StatusCode != http.StatusSeeOther {
		t.Fatal("still signed in after wipe")
	}
	x.login()
	_, body := x.get("/")
	if strings.Contains(body, "Head office") {
		t.Fatal("wipe kept a cluster")
	}
}

func fmt64(n int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + itoa(n)) }

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
