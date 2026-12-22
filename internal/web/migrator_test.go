package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/mockpve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/mockvc"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

func newMigTC(t *testing.T) *tc {
	app := New(Config{Version: "test", AccessCode: code, Mode: ModeMigrator})
	srv := httptest.NewTLSServer(app.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	c := srv.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &tc{t: t, srv: srv, c: c}
}

func (x *tc) waitDone(loc string) {
	x.t.Helper()
	for i := 0; i < 400; i++ {
		_, js := x.get(loc + "/progress")
		var p struct{ Status string }
		_ = json.Unmarshal([]byte(js), &p)
		switch p.Status {
		case "done":
			return
		case "failed":
			_, page := x.get(loc)
			x.t.Fatalf("read failed: %s", page)
		}
		time.Sleep(50 * time.Millisecond)
	}
	x.t.Fatal("read did not finish")
}

func TestMigratorFlow(t *testing.T) {
	vc, err := mockvc.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vc.Close()
	dr := mockpve.Start(mockpve.DRSite())
	defer dr.Close()

	x := newMigTC(t)
	for _, pg := range []string{"/login", "/terms"} {
		_, body := x.get(pg)
		if strings.Contains(body, "DR sizing") || !strings.Contains(body, "vCenter") {
			t.Fatalf("%s uses the DR wording", pg)
		}
	}
	x.login()
	tok := x.csrf()

	// the DR pages are not there in migrator mode
	for _, p := range []string{"/guests", "/questions"} {
		if r, _ := x.get(p); r.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", p, r.StatusCode)
		}
	}
	_, ov := x.get("/")
	for _, want := range []string{"Plan a VMware to Proxmox migration", `href="/vms"`, "Add vCenter", "Discover · Migrator"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("overview lacks %q", want)
		}
	}

	// a wrong password is caught after the certificate is trusted
	r, body := x.post("/vcenters/new", url.Values{"csrf": {tok}, "label": {"Head office"}, "address": {vc.URL.Host}, "user": {mockvc.User}, "password": {"wrong"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("add vCenter: %d %s", r.StatusCode, body)
	}
	trust := r.Header.Get("Location")
	_, page := x.get(trust)
	if !strings.Contains(page, "SHA-256") || !strings.Contains(page, "this vCenter") {
		t.Fatal("vCenter trust page wrong")
	}
	r, body = x.post(trust, url.Values{"csrf": {tok}, "match": {"yes"}})
	if r.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte("refused the user name or password")) {
		t.Fatalf("wrong password: %d %s", r.StatusCode, body)
	}

	// the right one reads
	r, _ = x.post("/vcenters/new", url.Values{"csrf": {tok}, "label": {"Head office"}, "address": {vc.URL.Host}, "user": {mockvc.User}, "password": {mockvc.Password}})
	r, _ = x.post(r.Header.Get("Location"), url.Values{"csrf": {tok}, "match": {"yes"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("trust: %d", r.StatusCode)
	}
	src := r.Header.Get("Location")
	if !strings.HasPrefix(src, "/vcenters/") {
		t.Fatalf("went to %s", src)
	}
	x.waitDone(src)
	_, page = x.get(src)
	if !strings.Contains(page, "Hosts: 7. Virtual machines: 9. Datastores: 2.") || strings.Contains(page, "%!") {
		t.Fatal("vCenter summary line is wrong")
	}
	for _, want := range []string{"sql01", "vsanDatastore", "DC0_C0_H0", "Blocked", "Warm"} {
		if !strings.Contains(page, want) {
			t.Fatalf("vCenter page lacks %q", want)
		}
	}
	if strings.Contains(page, mockvc.Password+"<") {
		t.Fatal("the password is on a page")
	}

	// the target cluster: no role choice, labelled as the target
	_, add := x.get("/clusters/new")
	if strings.Contains(add, `value="production"`) || !strings.Contains(add, "target Proxmox cluster") {
		t.Fatal("target add page should not offer production")
	}
	if strings.Contains(add, "discoverprod") || strings.Contains(add, "DR site") || !strings.Contains(add, "For example root@pam!discoverdr") {
		t.Fatal("target add page should not use DR wording")
	}
	r, _ = x.post("/clusters/new", url.Values{"csrf": {tok}, "label": {"Proxmox new"}, "role": {"production"}, "address": {dr.Endpoint()},
		"token_id": {dr.TokenID()}, "secret": {dr.Secret()}})
	r, _ = x.post(r.Header.Get("Location"), url.Values{"csrf": {tok}, "match": {"yes"}})
	tgt := r.Header.Get("Location")
	x.waitDone(tgt)

	// VMs: templates start unticked, the rest ticked
	_, vms := x.get("/vms")
	if !strings.Contains(vms, "Migration settings") || !strings.Contains(vms, "Proxmox new") {
		t.Fatal("vms page lacks settings")
	}
	row := func(page, name string) string {
		for _, r := range strings.Split(page, `<tr class="guest`) {
			if end := strings.Index(r, "</tr>"); end > 0 && strings.Contains(r[:end], "<td>"+name+"</td>") {
				return r[:end]
			}
		}
		return ""
	}
	if rr := row(vms, "vdi-gold"); rr == "" || strings.Contains(rr, "checked") {
		t.Fatalf("template should be unticked: %q", rr)
	}
	if rr := row(vms, "sql01"); !strings.Contains(rr, "checked") || !strings.Contains(rr, "m-warm") {
		t.Fatalf("sql01 should be ticked and warm: %q", rr)
	}
	// untick legacy-bsd and set the link to 10 Gbit/s
	var keep []string
	for _, m := range vmBox.FindAllStringSubmatch(vms, -1) {
		if !strings.Contains(row(vms, "legacy-bsd"), m[1]) && strings.Contains(m[0], "checked") {
			keep = append(keep, m[1])
		}
	}
	v := url.Values{"csrf": {tok}, "vms_shown": {"1"}, "vm": keep, "company": {"Acme Ltd"}, "link_mbps": {"10000"}, "sync_minutes": {"30"}, "action": {"next"}}
	r, _ = x.post("/vms", v)
	if r.Header.Get("Location") != "/report" {
		t.Fatalf("next went to %s", r.Header.Get("Location"))
	}
	_, vms = x.get("/vms")
	if rr := row(vms, "legacy-bsd"); strings.Contains(rr, "checked") {
		t.Fatal("untick did not stick")
	}
	if !strings.Contains(vms, `value="10000"`) || !strings.Contains(vms, `value="30"`) {
		t.Fatal("settings did not stick")
	}

	_, rp := x.get("/report")
	for _, want := range []string{"VMs to migrate", "Warm", "Blocked", "Target fit"} {
		if !strings.Contains(rp, want) {
			t.Fatalf("report page lacks %q", want)
		}
	}
	for _, lang := range []string{"en", "ja", "ko"} {
		r, pdf := x.post("/report", url.Values{"csrf": {tok}, "action": {"pdf"}, "rep_lang": {lang}})
		if r.StatusCode != 200 || !bytes.HasPrefix(pdf, []byte("%PDF")) {
			t.Fatalf("pdf %s: %d %.200s", lang, r.StatusCode, pdf)
		}
		if !strings.Contains(r.Header.Get("Content-Disposition"), "KVMDR_Migrator_Acme_Ltd") {
			t.Fatalf("file name: %s", r.Header.Get("Content-Disposition"))
		}
	}
	r, js := x.post("/report", url.Values{"csrf": {tok}, "action": {"json"}, "rep_lang": {"en"}, "anon": {"1"}})
	var plan model.MigReport
	if err := json.Unmarshal(js, &plan); err != nil || r.StatusCode != 200 {
		t.Fatalf("json: %d %v", r.StatusCode, err)
	}
	if !plan.Anonymised || len(plan.Sources) != 1 || len(plan.Targets) != 1 {
		t.Fatalf("plan: %+v", plan.Settings)
	}
	for _, vm := range plan.Sources[0].VMs {
		if strings.Contains(string(js), "sql01") || len(vm.IPs) > 0 {
			t.Fatal("anonymised plan still has names or addresses")
		}
		if vm.Plan.Method == "" {
			t.Fatalf("%s has no method", vm.Name)
		}
	}
	r, csv := x.post("/report", url.Values{"csrf": {tok}, "action": {"csv"}, "rep_lang": {"en"}})
	if r.StatusCode != 200 || !bytes.Contains(csv, []byte("sql01")) || !bytes.HasPrefix(csv, []byte("vcenter,vm_id,name")) {
		t.Fatalf("csv: %d %.200s", r.StatusCode, csv)
	}

	// wipe forgets the vCenter too
	x.post("/wipe", url.Values{"csrf": {tok}})
	x.login()
	_, ov = x.get("/")
	if strings.Contains(ov, "Head office") {
		t.Fatal("wipe left the vCenter")
	}
}

var vmBox = regexp.MustCompile(`<input type="checkbox" class="protect" name="vm" value="([^"]+)"[^>]*>`)
