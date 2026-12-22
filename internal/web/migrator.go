package web

// Discover for Migrator: vCenter sources read through a read only user, a
// Proxmox VE target read through a PVEAuditor token, and a migration plan.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/report"
	"github.com/ravi-gitprime/kvmdr-discover/internal/vmware"
)

func (s *Server) mig() bool { return s.cfg.Mode == ModeMigrator }

// source is one vCenter the user added. The password is never stored here.
type source struct {
	ID       string
	Label    string
	Endpoint string
	User     string
	Pin      []byte
	Status   string
	ErrKey   string
	ErrArg   string
	Prog     *vmware.Progress
	Data     *model.VCenter
	cancel   context.CancelFunc
}

func (s *State) findSource(id string) *source {
	for _, c := range s.sources {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func incKey(srcID, vmID string) string { return srcID + "/" + vmID }

// migSnapshot is the report as it stands, with each VM's tick. Call with the lock held.
func (s *State) migSnapshot() *model.MigReport {
	r := &model.MigReport{Settings: s.mset, Anonymised: s.anon}
	for _, c := range s.sources {
		if c.Status != stDone || c.Data == nil {
			continue
		}
		b, _ := json.Marshal(c.Data)
		var vc model.VCenter
		_ = json.Unmarshal(b, &vc)
		for i := range vc.VMs {
			vc.VMs[i].Include = s.include[incKey(c.ID, vc.VMs[i].ID)]
		}
		r.Sources = append(r.Sources, vc)
	}
	for _, c := range s.clusters {
		if c.Status == stDone && c.Data != nil {
			b, _ := json.Marshal(c.Data)
			var cl model.Cluster
			_ = json.Unmarshal(b, &cl)
			r.Targets = append(r.Targets, cl)
		}
	}
	if r.Settings.TargetID == "" && len(r.Targets) > 0 {
		r.Settings.TargetID = r.Targets[0].ID
	}
	vmware.PlanAll(r)
	return r
}

// migTodo is what is missing before the report can be made.
func (s *State) migTodo() []string {
	var out []string
	var src, tgt bool
	for _, c := range s.sources {
		if c.Status == stDone {
			src = true
		}
	}
	for _, c := range s.clusters {
		if c.Status == stDone {
			tgt = true
		}
	}
	if !src {
		out = append(out, "m.todo_source")
	}
	if !tgt {
		out = append(out, "m.todo_target")
	}
	return out
}

// ---------- overview ----------

type srcRow struct {
	ID, Label, Version, Status, StatusText string
	Hosts, VMs                             int
}

type migOverviewData struct {
	Sources []srcRow
	Targets []clusterRow
}

func (s *Server) migOverview(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "m.ov.title")
	var d migOverviewData
	s.st.mu.Lock()
	for _, c := range s.st.sources {
		row := srcRow{ID: c.ID, Label: c.Label, Status: c.Status, StatusText: i18n.T(p.Lang, "st."+c.Status)}
		if c.Data != nil {
			row.Version, row.Hosts, row.VMs = c.Data.Version, len(c.Data.Hosts), len(c.Data.VMs)
		}
		d.Sources = append(d.Sources, row)
	}
	d.Targets = s.rows(p.Lang)
	s.st.mu.Unlock()
	p.D = d
	s.render(w, "m_overview", p)
}

// ---------- add a vCenter ----------

type vcForm struct {
	Label, Address, User string
	Port                 int
}

// normaliseVC turns "vc.corp.local" or "10.0.0.5:8443" into host:port, 443 by default.
func normaliseVC(in string) (string, error) {
	in = strings.TrimSpace(in)
	in = strings.TrimPrefix(strings.TrimPrefix(in, "https://"), "http://")
	if i := strings.IndexAny(in, "/?#"); i >= 0 {
		in = in[:i]
	}
	if in == "" || strings.ContainsAny(in, " \t@") {
		return "", errors.New("bad address")
	}
	host, port, err := net.SplitHostPort(in)
	if err != nil {
		host, port = strings.Trim(in, "[]"), "443"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", errors.New("bad port")
	}
	if host == "" || !hostOK.MatchString(host) {
		return "", errors.New("bad host")
	}
	return net.JoinHostPort(host, port), nil
}

var hostOK = regexp.MustCompile(`^[A-Za-z0-9.\-:%]{1,253}$`)

var userOK = regexp.MustCompile(`^[^\x00-\x1f<>]{1,128}$`)

func (s *Server) vcAddPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "m.add.title")
	p.D = vcForm{User: "discover@vsphere.local", Port: s.port()}
	s.render(w, "vcadd", p)
}

func (s *Server) vcAddPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "m.add.title")
	f := vcForm{Label: strings.TrimSpace(r.PostForm.Get("label")), Address: strings.TrimSpace(r.PostForm.Get("address")),
		User: strings.TrimSpace(r.PostForm.Get("user")), Port: s.port()}
	password := r.PostForm.Get("password")
	p.D = f
	fail := func(msg string) {
		p.Error = msg
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "vcadd", p)
	}
	if !labelOK.MatchString(f.Label) {
		fail(p.T("e.label"))
		return
	}
	ep, err := normaliseVC(f.Address)
	if err != nil {
		fail(p.T("m.e.address"))
		return
	}
	if !userOK.MatchString(f.User) {
		fail(p.T("m.e.user"))
		return
	}
	if password == "" || len(password) > 256 {
		fail(p.T("m.e.password"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	info, err := pve.Probe(ctx, ep)
	if err != nil {
		fail(netMessage(p.Lang, ep, err))
		return
	}
	pid := randHex(16)
	s.st.mu.Lock()
	s.st.sweep()
	s.st.pending[pid] = &pending{Kind: "vc", Label: f.Label, Endpoint: ep, TokenID: f.User, secret: password, Cert: info, created: time.Now()}
	s.st.mu.Unlock()
	http.Redirect(w, r, "/trust/"+pid, http.StatusSeeOther)
}

// vcTrusted runs once the user has matched the certificate.
func (s *Server) vcTrusted(w http.ResponseWriter, r *http.Request, p page, pd *pending, pin []byte) {
	id, errMsg := s.vcStart(r.Context(), p.Lang, pd.Again, pd.Label, pd.Endpoint, pd.TokenID, pd.secret, pin)
	pd.secret = ""
	if errMsg != "" {
		p.Error = errMsg
		p.Title = p.T("m.add.title")
		p.D = vcForm{Label: pd.Label, Address: pd.Endpoint, User: pd.TokenID, Port: s.port()}
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "vcadd", p)
		return
	}
	http.Redirect(w, r, "/vcenters/"+id, http.StatusSeeOther)
}

func vcMessage(lang, ep string, err error) string {
	if errors.Is(err, vmware.ErrAuth) {
		return i18n.T(lang, "m.e.auth")
	}
	var ne *pve.NetError
	if errors.As(err, &ne) {
		return netMessage(lang, ep, err)
	}
	return i18n.F(lang, "m.e.connect", ep)
}

// vcStart signs in, then reads the vCenter in the background. The password
// lives only in this call; the session it opens is closed when the read ends.
func (s *Server) vcStart(ctx context.Context, lang, againID, label, ep, user, password string, pin []byte) (string, string) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := vmware.Dial(cctx, ep, user, password, pin)
	if err != nil {
		log.Printf("vcenter %s: %v", ep, err)
		return "", vcMessage(lang, ep, err)
	}
	s.st.mu.Lock()
	var c *source
	if againID != "" {
		c = s.st.findSource(againID)
	}
	if c == nil {
		c = &source{ID: randHex(4), Label: label, Endpoint: ep, User: user, Pin: pin}
		s.st.sources = append(s.st.sources, c)
	} else if c.Status == stReading {
		s.st.mu.Unlock()
		conn.Close()
		return "", i18n.T(lang, "e.busy")
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 60*time.Minute)
	c.Status, c.ErrKey, c.ErrArg, c.cancel = stReading, "", "", rcancel
	c.Prog = &vmware.Progress{Running: true, Started: time.Now()}
	prog := c.Prog
	data := &model.VCenter{ID: c.ID, Label: c.Label}
	s.st.mu.Unlock()

	go func() {
		defer rcancel()
		defer conn.Close()
		err := vmware.Collect(rctx, conn, data, prog)
		s.st.mu.Lock()
		defer s.st.mu.Unlock()
		prog.Running, prog.Ended = false, time.Now()
		if s.st.findSource(c.ID) == nil {
			return
		}
		if err != nil {
			c.Status, c.ErrKey, c.ErrArg = stFailed, "prog.failed", scrubErr(err)
			return
		}
		for _, o := range s.st.sources {
			if o != c && o.Data != nil && o.Data.Name == data.Name && sameVMs(o.Data, data) {
				c.Data, c.Status, c.ErrKey, c.ErrArg = nil, stFailed, "e.duplicate", o.Label
				return
			}
		}
		c.Data, c.Status = data, stDone
		for _, vm := range data.VMs {
			k := incKey(c.ID, vm.ID)
			if _, ok := s.st.include[k]; !ok {
				s.st.include[k] = vmware.DefaultInclude(&vm)
			}
		}
	}()
	return c.ID, ""
}

// sameVMs is true when two reads hold the same VMs (the same vCenter added twice).
func sameVMs(a, b *model.VCenter) bool {
	if len(a.VMs) == 0 || len(a.VMs) != len(b.VMs) {
		return false
	}
	ids := map[string]bool{}
	for _, v := range a.VMs {
		ids[v.UUID+v.ID] = true
	}
	for _, v := range b.VMs {
		if !ids[v.UUID+v.ID] {
			return false
		}
	}
	return true
}

// ---------- one vCenter ----------

type vcData struct {
	srcRow
	Endpoint, User, Err string
	Name, Build         string
	NHosts, NVMs        int
	Hosts               []model.ESXHost
	Datastores          []model.Datastore
	Clusters            []model.VCluster
	VMs                 []vmRow
	MoreVMs             int
	Warnings            []string
}

func (s *Server) vcPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "m.ov.sources")
	s.st.mu.Lock()
	c := s.st.findSource(r.PathValue("id"))
	if c == nil {
		s.st.mu.Unlock()
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	d := vcData{srcRow: srcRow{ID: c.ID, Label: c.Label, Status: c.Status, StatusText: i18n.T(p.Lang, "st."+c.Status)}, Endpoint: c.Endpoint, User: c.User}
	if c.ErrKey != "" {
		d.Err = i18n.F(p.Lang, c.ErrKey, c.ErrArg)
	}
	if c.Data != nil {
		v := c.Data
		d.Version, d.Name, d.Build, d.Hosts, d.Datastores, d.Clusters = v.Version, v.Name, v.Build, v.Hosts, v.Datastores, v.Clusters
		d.srcRow.Hosts, d.srcRow.VMs = len(v.Hosts), len(v.VMs)
		d.NHosts, d.NVMs = len(v.Hosts), len(v.VMs)
		local := vmware.LocalDatastores(v)
		for i, vm := range v.VMs {
			if i >= 200 {
				d.MoreVMs = len(v.VMs) - i
				break
			}
			vm.Plan = vmware.PlanVM(&vm, s.st.mset, local)
			d.VMs = append(d.VMs, newVMRow(p.Lang, c.ID, vm, false))
		}
		for _, wn := range v.Warnings {
			d.Warnings = append(d.Warnings, wn)
		}
	}
	s.st.mu.Unlock()
	p.Title = d.Label
	p.D = d
	s.render(w, "vc", p)
}

func (s *Server) vcProgress(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	s.st.mu.Lock()
	c := s.st.findSource(r.PathValue("id"))
	out := map[string]any{"status": "gone"}
	if c != nil {
		out["status"] = c.Status
		if c.Prog != nil {
			snap := c.Prog.Snapshot()
			pct := map[string]int{"mprog.hosts": 5, "mprog.datastores": 10, "mprog.vms": 20}[snap.Stage]
			if snap.Stage == "mprog.stats" {
				pct = 30
				if snap.Total > 0 {
					pct += snap.Done * 70 / snap.Total
				}
			}
			out["pct"] = pct
			out["stage"] = i18n.T(s.lang(cs), snap.Stage)
		}
	}
	s.st.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) vcAgainPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	lang := s.lang(cs)
	id := r.PathValue("id")
	s.st.mu.Lock()
	c := s.st.findSource(id)
	var label, ep, user string
	var pin []byte
	if c != nil {
		label, ep, user, pin = c.Label, c.Endpoint, c.User, c.Pin
	}
	s.st.mu.Unlock()
	if c == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	password := r.PostForm.Get("password")
	if password == "" {
		s.flashError(cs, i18n.T(lang, "m.e.password"))
		http.Redirect(w, r, "/vcenters/"+id, http.StatusSeeOther)
		return
	}
	if _, msg := s.vcStart(r.Context(), lang, id, label, ep, user, password, pin); msg != "" {
		s.flashError(cs, msg)
	}
	http.Redirect(w, r, "/vcenters/"+id, http.StatusSeeOther)
}

func (s *Server) vcRemovePost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	id := r.PathValue("id")
	s.st.mu.Lock()
	for i, c := range s.st.sources {
		if c.ID == id {
			if c.cancel != nil {
				c.cancel()
			}
			s.st.sources = append(s.st.sources[:i], s.st.sources[i+1:]...)
			break
		}
	}
	for k := range s.st.include {
		if strings.HasPrefix(k, id+"/") {
			delete(s.st.include, k)
		}
	}
	s.st.mu.Unlock()
	s.flash(cs, "removed")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------- VMs and settings ----------

type vmRow struct {
	Key, Name, OS, Power, Method, MethodKey, Path string
	VCPUs                                         int
	Mem, Prov, Copy                               float64
	Include, CBT, VSAN                            bool
	Thin, Thick                                   int
	Issues                                        []string // blockers then notes
	Blockers, Notes                               []string
	Search                                        string
}

func newVMRow(lang, srcID string, vm model.VM, inc bool) vmRow {
	row := vmRow{Key: incKey(srcID, vm.ID), Name: vm.Name, OS: vm.GuestName, Power: i18n.T(lang, "m.power."+vm.PowerState),
		Method: i18n.T(lang, "m.method."+vm.Plan.Method), MethodKey: vm.Plan.Method, Path: vm.Plan.ReadPath,
		VCPUs: vm.VCPUs, Mem: float64(vm.MemBytes), Prov: float64(vm.ProvisionedBytes), Copy: float64(vm.Plan.CopyBytes),
		Include: inc, CBT: vm.CBT, VSAN: vm.Plan.VSAN}
	if vm.Template {
		row.Power = i18n.T(lang, "m.template")
	}
	for _, d := range vm.Disks {
		if d.Provisioning == "thin" {
			row.Thin++
		} else {
			row.Thick++
		}
	}
	for _, b := range vm.Plan.Blockers {
		row.Blockers = append(row.Blockers, i18n.T(lang, "m."+b))
	}
	for _, n := range vm.Plan.Notes {
		row.Notes = append(row.Notes, i18n.T(lang, "m."+n))
	}
	row.Issues = append(append([]string(nil), row.Blockers...), row.Notes...)
	row.Search = strings.ToLower(strings.Join([]string{vm.Name, vm.GuestName, vm.Cluster, vm.Host, row.Method}, " "))
	return row
}

type vmGroup struct {
	Label string
	Rows  []vmRow
}

type targetOpt struct {
	ID, Label string
	On        bool
}

type vmsData struct {
	Groups   []vmGroup
	Settings model.MigSettings
	Targets  []targetOpt
	Stores   []targetOpt
	Count    int
	Total    int
}

func (s *Server) vmsData(lang string) vmsData {
	d := vmsData{Settings: s.st.mset}
	rep := s.st.migSnapshot()
	for _, c := range rep.Targets {
		d.Targets = append(d.Targets, targetOpt{ID: c.ID, Label: c.Label, On: c.ID == rep.Settings.TargetID})
	}
	_, tc := vmware.TargetFit(rep)
	if tc != nil {
		chosen := vmware.TargetStorage(tc, rep.Settings.TargetStore)
		for _, st := range vmware.DiskStorages(tc) {
			free := float64(st.Total) - float64(min(st.Used, st.Total))
			d.Stores = append(d.Stores, targetOpt{ID: st.Name, Label: st.Name + " (" + st.Type + ", " + fmtBytesWeb(free) + ")", On: chosen != nil && chosen.Name == st.Name})
		}
	}
	for _, vc := range rep.Sources {
		g := vmGroup{Label: vc.Label}
		for _, vm := range vc.VMs {
			g.Rows = append(g.Rows, newVMRow(lang, vc.ID, vm, vm.Include))
			d.Total++
			if vm.Include {
				d.Count++
			}
		}
		d.Groups = append(d.Groups, g)
	}
	return d
}

func (s *Server) vmsPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "vms", "m.vms.title")
	s.st.mu.Lock()
	p.D = s.vmsData(p.Lang)
	s.st.mu.Unlock()
	s.render(w, "vms", p)
}

func (s *Server) vmsPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	f := r.PostForm
	s.st.mu.Lock()
	on := map[string]bool{}
	for _, k := range f["vm"] {
		on[k] = true
	}
	if f.Get("vms_shown") == "1" {
		for k := range s.st.include {
			s.st.include[k] = on[k]
		}
	}
	st := &s.st.mset
	st.Company = clip(strings.TrimSpace(f.Get("company")), 100)
	if v, err := strconv.ParseFloat(strings.TrimSpace(f.Get("link_mbps")), 64); err == nil && v >= 1 && v <= 400000 {
		st.LinkMbps = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(f.Get("sync_minutes"))); err == nil && v >= 5 && v <= 1440 {
		st.SyncMinutes = v
	}
	if t := f.Get("target"); t != "" && s.st.find(t) != nil {
		if t != st.TargetID {
			st.TargetStore = ""
		}
		st.TargetID = t
	}
	if v := f.Get("target_storage"); v != "" {
		st.TargetStore = clip(v, 100)
	}
	s.st.mu.Unlock()
	s.flash(cs, "saved")
	next := "/vms"
	if f.Get("action") == "next" {
		next = "/report"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// ---------- report ----------

type migReportData struct {
	RepLang     string
	Anon        bool
	Todo        []string
	ShowSummary bool
	Tiles       []tile
	Checks      []tile
}

func (s *Server) migReportData(lang string) migReportData {
	d := migReportData{RepLang: s.st.repLang, Anon: s.st.anon}
	if d.RepLang == "" {
		d.RepLang = lang
	}
	for _, k := range s.st.migTodo() {
		d.Todo = append(d.Todo, i18n.T(lang, k))
	}
	rep := s.st.migSnapshot()
	if len(rep.Sources) == 0 {
		return d
	}
	d.ShowSummary = true
	T := func(k string) string { return i18n.T(lang, k) }
	t := vmware.Sum(rep)
	fit, tc := vmware.TargetFit(rep)
	status := fit.Overall()
	fitText := T("fit." + status)
	tgt := ""
	if tc == nil {
		fitText = T("m.fit.none")
	} else {
		tgt = tc.Label
	}
	d.Tiles = []tile{
		{T("m.tile.vms"), strconv.Itoa(t.VMs), i18n.F(lang, "m.tile.vms_sub", t.Windows, t.Linux, t.Other), ""},
		{T("m.tile.warm"), strconv.Itoa(t.Warm), T("m.tile.warm_sub"), "fit-ok"},
		{T("m.tile.cold"), strconv.Itoa(t.Cold), T("m.tile.cold_sub"), ""},
		{T("m.tile.blocked"), strconv.Itoa(t.Blocked), T("m.tile.blocked_sub"), map[bool]string{true: "fit-fail", false: ""}[t.Blocked > 0]},
		{T("m.tile.copy"), fmtBytesWeb(t.Copy), i18n.F(lang, "m.tile.copy_sub", fmtBytesWeb(t.Provisioned)), ""},
		{T("m.tile.target"), fmtBytesWeb(t.Target), T("m.tile.target_sub"), ""},
		{T("m.tile.time"), hoursWeb(lang, t.FirstHours), i18n.F(lang, "m.tile.time_sub", fmtMbpsWeb(rep.Settings.LinkMbps)), ""},
		{T("m.tile.vsan"), strconv.Itoa(t.VSAN), T("m.tile.vsan_sub"), ""},
		{T("m.tile.fit"), fitText, tgt, "fit-" + status},
	}
	for _, c := range fit.Checks {
		d.Checks = append(d.Checks, tile{Label: T("m.chk." + c.Key), Value: T("fit." + c.Status), Class: "fit-" + c.Status})
	}
	return d
}

func hoursWeb(lang string, h float64) string {
	if h >= 48 {
		return i18n.F(lang, "p.days", float64(int(h/24*10+0.5))/10)
	}
	if h < 0.1 {
		h = 0.1
	}
	return i18n.F(lang, "p.hours", float64(int(h*10+0.5))/10)
}

func (s *Server) migReportPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "report", "r.title")
	s.st.mu.Lock()
	p.D = s.migReportData(p.Lang)
	s.st.mu.Unlock()
	s.render(w, "m_report", p)
}

func (s *Server) migReportPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "report", "r.title")
	f := r.PostForm
	s.st.mu.Lock()
	s.st.repLang = i18n.Norm(f.Get("rep_lang"))
	s.st.anon = f.Get("anon") == "1"
	todo := s.st.migTodo()
	rep := s.st.migSnapshot()
	repLang := s.st.repLang
	s.st.mu.Unlock()

	action := oneOf(f.Get("action"), "pdf", "json", "csv")
	if action == "" {
		s.flash(cs, "saved")
		http.Redirect(w, r, "/report", http.StatusSeeOther)
		return
	}
	if len(todo) > 0 {
		http.Redirect(w, r, "/report", http.StatusSeeOther)
		return
	}
	now := s.now()
	opt := report.Options{Lang: repLang, Version: s.cfg.Version, Now: now}
	var out []byte
	var err error
	ctype, ext := "application/pdf", ".pdf"
	switch action {
	case "pdf":
		out, err = report.BuildMig(rep, opt)
	case "json", "csv":
		var prep *model.MigReport
		if prep, err = report.PrepareMig(rep, opt); err == nil {
			if action == "json" {
				out, err = report.MigJSON(prep)
				ctype, ext = "application/json", ".json"
			} else {
				out, err = report.MigCSV(prep)
				ctype, ext = "text/csv; charset=utf-8", ".csv"
			}
		}
	}
	if err != nil {
		log.Printf("report: %v", err)
		p.Error = p.F("e.report", err.Error())
		s.st.mu.Lock()
		p.D = s.migReportData(p.Lang)
		s.st.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		s.render(w, "m_report", p)
		return
	}
	name := strings.TrimSpace("KVMDR Migrator " + rep.Settings.Company + " " + now.UTC().Format("2006-01-02"))
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", strings.Replace(contentDisposition(name+ext), "KVMDR_Discover.pdf", "KVMDR_Migrator"+ext, 1))
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	_, _ = w.Write(out)
}
