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
	app := New(Config{Version: "test", AccessCode: code, OwnMACs: []string{strings.ToLower(mockpve.DiscoverMAC)}})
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
	r, _ := x.post("/login", url.Values{"code": {"abcd-efgh-jkmn"}, "lang": {"en"}, "agree": {"1"}})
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
	r, _ = x.post("/login", url.Values{"code": {"WRONG CODE 12"}, "agree": {"1"}})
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

func TestTermsAndReadOnly(t *testing.T) {
	x := newTC(t)
	_, body := x.get("/login")
	for _, want := range []string{"KVMDR Discover is read only.", `name="agree"`, `href="/terms?lang=en"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("sign in page lacks %s", want)
		}
	}
	// the right code without agreeing to the terms does not sign in
	r, out := x.post("/login", url.Values{"code": {code}, "lang": {"en"}})
	if r.StatusCode != http.StatusBadRequest || !strings.Contains(string(out), "agree to the terms of use") {
		t.Fatalf("sign in without agreeing: %d", r.StatusCode)
	}
	// the terms can be read before signing in, in each language
	for lang, want := range map[string]string{"en": "England and Wales", "ja": "イングランドおよびウェールズ", "ko": "잉글랜드 및 웨일스"} {
		r, page := x.get("/terms?lang=" + lang)
		if r.StatusCode != 200 || !strings.Contains(page, want) || !strings.Contains(page, "17289429") {
			t.Fatalf("terms page %s: %d", lang, r.StatusCode)
		}
		if !strings.Contains(page, `href="/terms?lang=ko"`) {
			t.Fatalf("terms page %s: language links do not stay on the terms", lang)
		}
	}
	x.login()
	r, page := x.get("/terms")
	if r.StatusCode != 200 || !strings.Contains(page, `href="/guests"`) {
		t.Fatal("terms page signed in has no navigation")
	}
	_, page = x.get("/clusters/new")
	if !strings.Contains(page, "KVMDR Discover is read only.") {
		t.Fatal("Add page has no read only note")
	}
}

func TestAddPageTokens(t *testing.T) {
	x := newTC(t)
	x.login()
	_, page := x.get("/clusters/new")
	for _, want := range []string{`value="root@pam!discoverprod"`, "pveum user token remove root@pam discoverprod 2&gt;/dev/null",
		"pveum user token add root@pam discoverprod --privsep 1", "pveum user token remove root@pam discoverdr 2&gt;/dev/null"} {
		if !strings.Contains(page, want) {
			t.Fatalf("Add page lacks %s", want)
		}
	}
	if !strings.Contains(page, "Your browser to Discover: TCP 8442") || !strings.Contains(page, "Discover to each Proxmox node: TCP 8006") {
		t.Fatal("Add page lacks the firewall rules")
	}
	if !strings.Contains(page, `<div class="cmd" data-role="dr" hidden>`) || strings.Contains(page, `data-role="production" hidden`) {
		t.Fatal("production commands should show, DR site commands hide")
	}
	_, page = x.get("/clusters/new?role=dr")
	if !strings.Contains(page, `name="token_id" id="tokenID" value="root@pam!discoverdr"`) || !strings.Contains(page, `<div class="cmd" data-role="production" hidden>`) {
		t.Fatal("DR site Add page should default to the discoverdr token and its commands")
	}
}

func TestCookieFlags(t *testing.T) {
	x := newTC(t)
	r, _ := x.post("/login", url.Values{"code": {code}, "agree": {"1"}})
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
		x.post("/login", url.Values{"code": {"NOPE NOPE NOPE"}, "agree": {"1"}})
	}
	r, _ := x.post("/login", url.Values{"code": {code}, "agree": {"1"}})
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
	drPage := add("Osaka DR", "dr", dr)

	// a DR site's page shows what was found and leads to the report
	_, page := x.get(drPage)
	for _, want := range []string{"What Discover found", "dr1", "dr2", "dr-thin", "dr-files", "vmbr1", `href="/report">Report</a>`} {
		if !strings.Contains(page, want) {
			t.Fatalf("DR site page lacks %q", want)
		}
	}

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
	_, page = x.get(dup)
	if !strings.Contains(page, "already added as Head office") {
		t.Fatalf("duplicate not caught")
	}
	x.post(dup+"/remove", url.Values{"csrf": {tok}})

	// both sites are listed; DR site guests and Discover itself start unticked
	_, gp := x.get("/guests")
	for _, want := range []string{"Head office · Production", "Osaka DR · DR site", "This is KVMDR Discover"} {
		if !strings.Contains(gp, want) {
			t.Fatalf("guests page lacks %q", want)
		}
	}
	rowOf := func(name string) string {
		for _, row := range strings.Split(gp, `<tr class="guest"`) {
			if end := strings.Index(row, "</tr>"); end > 0 && strings.Contains(row[:end], "<td>"+name+"</td>") {
				return row[:end]
			}
		}
		return ""
	}
	for _, name := range []string{"kvmdr-discover", "dr-dc", "dr-files"} {
		if row := rowOf(name); row == "" || strings.Contains(row, "checked") {
			t.Fatalf("%s should be listed unticked: %q", name, row)
		}
	}
	if row := rowOf("web01"); !strings.Contains(row, "checked") {
		t.Fatal("production guests should start ticked")
	}
	keys := regexp.MustCompile(`name="g" value="([^"]+)"`).FindAllStringSubmatch(gp, -1)
	if len(keys) < 60 {
		t.Fatalf("guests listed: %d", len(keys))
	}
	// a group name that cannot be used keeps the page and names the guest
	bad := url.Values{"csrf": {tok}, "g": {keys[1][1]}, "p_" + keys[1][1]: {"1"}, "grp_" + keys[1][1]: {"<b>x"}}
	r, _ = x.post("/guests", bad)
	if r.Header.Get("Location") != "/guests" {
		t.Fatalf("bad group: went to %q", r.Header.Get("Location"))
	}
	if _, gp = x.get("/guests"); !strings.Contains(gp, "Group names cannot contain") {
		t.Fatal("bad group not reported")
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
	r, _ = x.post("/guests", form)
	if r.Header.Get("Location") != "/questions" {
		t.Fatalf("save on Guests should open Questions, went to %q", r.Header.Get("Location"))
	}
	_, qp := x.get("/questions")
	if !strings.Contains(qp, "Saved. "+fmt64(len(keys)-1)+" of "+fmt64(len(keys))+" guests chosen.") {
		t.Fatal("save on Guests not confirmed on Questions")
	}
	_, gp = x.get("/guests")
	if !strings.Contains(gp, fmt64(len(keys)-1)+" of "+fmt64(len(keys))+" guests chosen") {
		t.Fatal("guest choices not saved")
	}

	_, rp := x.get("/report")
	if !strings.Contains(rp, "Fill in the company") || !strings.Contains(rp, "disabled") {
		t.Fatal("report page should ask for the company first")
	}
	r, _ = x.post("/questions", url.Values{"csrf": {tok}, "company": {"Contoso"}, "email": {"it@contoso.example"}, "monthly": {"6"}, "link": {"1000"}, "compliance_all": {"1"}})
	if r.Header.Get("Location") != "/report" {
		t.Fatalf("save on Questions should open Report, went to %q", r.Header.Get("Location"))
	}
	if _, rp = x.get("/report"); !strings.Contains(rp, "Answers saved.") {
		t.Fatal("save on Questions not confirmed on Report")
	}
	if _, qp = x.get("/questions"); strings.Count(qp, `name="compliance" value=`) != 9 || strings.Count(qp, "checked") < 10 {
		t.Fatal("Select all did not tick every rule")
	}

	// the repository: the storages Discover found, DR site first; only those can be chosen
	if !strings.Contains(qp, `name="repo_state" value="exists"`) || strings.Contains(qp, `value="exists" disabled`) {
		t.Fatal("Exists now should be offered: the sites have NFS and shared LVM storage")
	}
	nfs, lvm := strings.Index(qp, "Osaka DR · dr-nfs · NFS · 90.0 TB free"), strings.Index(qp, "Head office · san-lvm · Shared LVM on FC or iSCSI")
	if nfs < 0 || lvm < 0 || nfs > lvm || strings.Contains(qp, "· local ·") || strings.Contains(qp, "· pbs ·") {
		t.Fatalf("repository choices wrong: nfs %d, lvm %d", nfs, lvm)
	}
	base := url.Values{"csrf": {tok}, "company": {"Contoso"}, "email": {"it@contoso.example"}, "monthly": {"6"}, "link": {"1000"}, "compliance_all": {"1"}}
	with := func(kv ...string) url.Values {
		v := url.Values{}
		for k, x := range base {
			v[k] = x
		}
		for i := 0; i+1 < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	r, out := x.post("/questions", with("repo_state", "exists", "repo_storage", "nope/elsewhere"))
	if r.StatusCode != http.StatusBadRequest || !strings.Contains(string(out), "Choose the storage that holds the repository") {
		t.Fatalf("a storage Discover did not find was accepted: %d", r.StatusCode)
	}
	key := regexp.MustCompile(`<option value="([^"]+/dr-nfs)"`).FindStringSubmatch(qp)
	if key == nil {
		t.Fatal("no dr-nfs option")
	}
	r, _ = x.post("/questions", with("repo_state", "exists", "repo_storage", key[1], "repo", "fc", "repo_free", "5"))
	if r.Header.Get("Location") != "/report" {
		t.Fatalf("existing repository not saved: %d", r.StatusCode)
	}
	if _, rp = x.get("/report"); !strings.Contains(rp, "dr-nfs · NFS") {
		t.Fatal("repository tile does not name the storage it exists on")
	}
	if _, qp = x.get("/questions"); !strings.Contains(qp, `value="exists" checked`) || !strings.Contains(qp, `/dr-nfs" selected`) || strings.Contains(qp, `name="repo" value="fc" checked`) {
		t.Fatal("existing repository answer not kept, or the typed kind kept with it")
	}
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

// A token that signs in without rights is stopped at Trust and read, with the
// rights it lacks; a wrong secret is told apart from missing rights.
func TestTokenProblems(t *testing.T) {
	env := mockpve.DRSite()
	env.NoRights = true
	s := mockpve.Start(env)
	defer s.Close()
	x := newTC(t)
	x.login()
	tok := x.csrf()
	try := func(secret string) string {
		r, body := x.post("/clusters/new", url.Values{"csrf": {tok}, "label": {"DR"}, "role": {"dr"}, "address": {s.Endpoint()},
			"token_id": {s.TokenID()}, "secret": {secret}})
		if r.StatusCode != http.StatusSeeOther {
			t.Fatalf("add: %d %s", r.StatusCode, body)
		}
		r, body = x.post(r.Header.Get("Location"), url.Values{"csrf": {tok}, "match": {"yes"}})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("trust should fail: %d", r.StatusCode)
		}
		return string(body)
	}
	if page := try(s.Secret()); !strings.Contains(page, "cannot read the whole cluster") || !strings.Contains(page, "Sys.Audit") {
		t.Fatalf("missing rights not named")
	}
	if page := try("11111111-2222-3333-4444-555555555555"); !strings.Contains(page, "Proxmox refused the token") {
		t.Fatalf("wrong secret not told apart")
	}
	if _, body := x.get("/"); strings.Contains(body, ">DR<") {
		t.Fatal("a refused cluster was added")
	}
}

func fmt64(n int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + itoa(n)) }

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
