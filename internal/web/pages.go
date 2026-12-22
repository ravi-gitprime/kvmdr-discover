package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ravi-gitprime/kvmdr-discover/internal/collect"
	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/report"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
)

// page is what every template gets.
type page struct {
	Lang    string
	Langs   []langOpt
	CSRF    string
	Nav     string
	Title   string
	Flash   string
	Error   string
	Authed  bool
	Version string
	Path    string
	Mig     bool // Discover for Migrator
	D       any
}

type langOpt struct {
	Code, Name string
	On         bool
}

// T and F use the Discover for Migrator wording of a shared key (mx.<key>)
// where there is one, so pages such as sign in and terms read right.
func (p page) T(k string) string           { return i18n.T(p.Lang, p.key(k)) }
func (p page) F(k string, a ...any) string { return i18n.F(p.Lang, p.key(k), a...) }

func (p page) key(k string) string {
	if p.Mig && i18n.Has("mx."+k) {
		return "mx." + k
	}
	return k
}

func (s *Server) newPage(lang, nav, titleKey string) page {
	p := page{Lang: i18n.Norm(lang), Nav: nav, Version: s.cfg.Version, Mig: s.mig()}
	p.Title = p.T(titleKey)
	for _, l := range i18n.Langs {
		p.Langs = append(p.Langs, langOpt{Code: l, Name: i18n.LangName[l], On: l == p.Lang})
	}
	return p
}

func (s *Server) authPage(r *http.Request, cs ctxSession, nav, titleKey string) page {
	s.sess.mu.Lock()
	lang, flash, flashErr := cs.se.lang, cs.se.flash, cs.se.flashErr
	cs.se.flash, cs.se.flashErr = "", ""
	s.sess.mu.Unlock()
	p := s.newPage(lang, nav, titleKey)
	p.Authed, p.CSRF, p.Flash, p.Error, p.Path = true, cs.se.csrf, flash, flashErr, r.URL.Path
	return p
}

func (s *Server) flash(cs ctxSession, key string) {
	s.flashText(cs, i18n.T(cs.se.lang, key))
}

// flashText shows msg once on the next page.
func (s *Server) flashText(cs ctxSession, msg string) {
	s.sess.mu.Lock()
	cs.se.flash = msg
	s.sess.mu.Unlock()
}

// flashError shows msg once on the next page, as an error.
func (s *Server) flashError(cs ctxSession, msg string) {
	s.sess.mu.Lock()
	cs.se.flashErr = msg
	s.sess.mu.Unlock()
}

func (s *Server) render(w http.ResponseWriter, name string, p page) {
	t := s.pages[name]
	if t == nil {
		http.Error(w, "missing page", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout.html", p); err != nil {
		log.Printf("page %s: %v", name, err)
		http.Error(w, "page error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// ---------- overview ----------

type clusterRow struct {
	ID, Label, Role, Version, Status, StatusText string
	Nodes, Guests                                int
}

func (s *Server) rows(lang string) []clusterRow {
	var out []clusterRow
	for _, c := range s.st.clusters {
		row := clusterRow{ID: c.ID, Label: c.Label, Role: i18n.T(lang, s.roleKey(c.Role)), Status: c.Status, StatusText: i18n.T(lang, "st."+c.Status)}
		if c.Data != nil {
			row.Version, row.Nodes, row.Guests = c.Data.Version, len(c.Data.Nodes), len(c.Data.Guests)
		}
		out = append(out, row)
	}
	return out
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "ov.title")
	s.st.mu.Lock()
	p.D = s.rows(p.Lang)
	s.st.mu.Unlock()
	s.render(w, "overview", p)
}

// roleKey names a cluster's role; in Discover for Migrator the Proxmox side is the target.
func (s *Server) roleKey(role string) string {
	if s.mig() {
		return "m.role.target"
	}
	return "role." + role
}

// ---------- add a cluster ----------

type addForm struct {
	Label, Role, Address, TokenID string
	Again                         *clusterRow
	Port                          int // Discover's HTTPS port, for the firewall rules
}

// port is the HTTPS port the pages are served on.
func (s *Server) port() int {
	if s.cfg.Port > 0 {
		return s.cfg.Port
	}
	return DefaultPort
}

func (s *Server) addPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "add.title")
	role := model.RoleProduction
	if r.URL.Query().Get("role") == model.RoleDR || s.mig() {
		role = model.RoleDR
	}
	p.D = addForm{Role: role, TokenID: defaultTokenID(role), Port: s.port()}
	s.render(w, "add", p)
}

// defaultTokenID is the token the Add page's steps create for a cluster of that role.
// Each role has its own name, so the commands for one site never touch the other's.
func defaultTokenID(role string) string {
	if role == model.RoleDR {
		return "root@pam!discoverdr"
	}
	return "root@pam!discoverprod"
}

var labelOK = regexp.MustCompile(`^[^\x00-\x1f<>]{1,60}$`)

func (s *Server) addPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "add.title")
	f := addForm{
		Label:   strings.TrimSpace(r.PostForm.Get("label")),
		Role:    r.PostForm.Get("role"),
		Address: strings.TrimSpace(r.PostForm.Get("address")),
		TokenID: strings.TrimSpace(r.PostForm.Get("token_id")),
		Port:    s.port(),
	}
	secret := strings.TrimSpace(r.PostForm.Get("secret"))
	if s.mig() {
		f.Role = model.RoleDR // the Proxmox side of a migration is always the target
	}
	if f.Role != model.RoleDR {
		f.Role = model.RoleProduction
	}
	p.D = f
	fail := func(msg string) {
		p.Error = msg
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "add", p)
	}
	if !labelOK.MatchString(f.Label) {
		fail(p.T("e.label"))
		return
	}
	ep, err := pve.NormaliseEndpoint(f.Address)
	if err != nil {
		fail(p.T("e.address"))
		return
	}
	if err := pve.ValidToken(f.TokenID, "00000000-0000-0000-0000-000000000000"); err != nil {
		fail(p.T("e.token_id"))
		return
	}
	if err := pve.ValidToken(f.TokenID, secret); err != nil {
		fail(p.T("e.secret"))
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
	s.st.pending[pid] = &pending{Label: f.Label, Role: f.Role, Endpoint: ep, TokenID: f.TokenID, secret: secret, Cert: info, created: time.Now()}
	s.st.mu.Unlock()
	http.Redirect(w, r, "/trust/"+pid, http.StatusSeeOther)
}

// netMessage turns a connection error into words for the user.
func netMessage(lang, ep string, err error) string {
	var ne *pve.NetError
	if errors.As(err, &ne) {
		switch ne.Kind {
		case "timeout", "refused", "unreachable", "dns", "tls", "cert_changed":
			return i18n.F(lang, "e."+ne.Kind, ep)
		}
	}
	if pve.IsUnauthorized(err) {
		return i18n.T(lang, "e.auth")
	}
	if pve.IsDenied(err) {
		return i18n.T(lang, "e.denied")
	}
	return i18n.F(lang, "e.connect", ep)
}

type trustData struct {
	PID             string
	Kind            string // "" for Proxmox, "vc" for vCenter
	Label, Endpoint string
	Cert            pve.CertInfo
	FP1, FP2        string
	Expires         string
}

func (s *Server) trustPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "trust.title")
	pid := r.PathValue("pid")
	s.st.mu.Lock()
	s.st.sweep()
	pd := s.st.pending[pid]
	var d trustData
	if pd != nil {
		d = trustData{PID: pid, Kind: pd.Kind, Label: pd.Label, Endpoint: pd.Endpoint, Cert: pd.Cert, Expires: pd.Cert.NotAfter.UTC().Format("2006-01-02")}
	}
	s.st.mu.Unlock()
	if pd == nil {
		http.Redirect(w, r, "/clusters/new", http.StatusSeeOther)
		return
	}
	d.FP1, d.FP2 = splitFP(d.Cert.SHA256)
	p.D = d
	s.render(w, "trust", p)
}

// splitFP breaks a fingerprint into two lines of 16 bytes.
func splitFP(fp string) (string, string) {
	if len(fp) < 48 {
		return fp, ""
	}
	return fp[:47], fp[48:]
}

func (s *Server) trustPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "trust.title")
	pid := r.PathValue("pid")
	s.st.mu.Lock()
	s.st.sweep()
	pd := s.st.pending[pid]
	s.st.mu.Unlock()
	if pd == nil {
		http.Redirect(w, r, "/clusters/new", http.StatusSeeOther)
		return
	}
	if r.PostForm.Get("match") != "yes" {
		p.Error = p.T("trust.must")
		d := trustData{PID: pid, Kind: pd.Kind, Label: pd.Label, Endpoint: pd.Endpoint, Cert: pd.Cert, Expires: pd.Cert.NotAfter.UTC().Format("2006-01-02")}
		d.FP1, d.FP2 = splitFP(d.Cert.SHA256)
		p.D = d
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "trust", p)
		return
	}
	pin, err := pve.ParseFingerprint(pd.Cert.SHA256)
	if err != nil {
		http.Error(w, "bad fingerprint", http.StatusInternalServerError)
		return
	}
	s.st.mu.Lock()
	delete(s.st.pending, pid)
	s.st.mu.Unlock()
	if pd.Kind == "vc" {
		s.vcTrusted(w, r, p, pd, pin)
		return
	}
	id, errMsg := s.start(r.Context(), p.Lang, pd.Again, pd.Label, pd.Role, pd.Endpoint, pd.TokenID, pd.secret, pin)
	pd.secret = ""
	if errMsg != "" {
		p.Error = errMsg
		p.D = addForm{Label: pd.Label, Role: pd.Role, Address: pd.Endpoint, TokenID: pd.TokenID, Port: s.port()}
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "add", p)
		return
	}
	http.Redirect(w, r, "/clusters/"+id, http.StatusSeeOther)
}

// start checks the token and reads the cluster in the background. The secret
// lives only in the client of that read, and goes when the read ends.
func (s *Server) start(ctx context.Context, lang, againID, label, role, ep, tokenID, secret string, pin []byte) (string, string) {
	client, err := pve.New(ep, tokenID, secret, pin)
	if err != nil {
		return "", i18n.T(lang, "e.secret")
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := client.Get(cctx, "/version", nil, nil); err != nil {
		return "", netMessage(lang, ep, err)
	}
	// A token that signs in but cannot read the whole cluster stops here, before reading.
	_, missing, err := collect.CheckRights(cctx, client)
	if err != nil {
		return "", netMessage(lang, ep, err)
	}
	if len(missing) > 0 {
		return "", i18n.F(lang, "e.rights", tokenID, strings.Join(missing, ", "))
	}

	s.st.mu.Lock()
	var c *cluster
	if againID != "" {
		c = s.st.find(againID)
	}
	if c == nil {
		c = &cluster{ID: randHex(4), Label: label, Role: role, Endpoint: ep, TokenID: tokenID, Pin: pin}
		s.st.clusters = append(s.st.clusters, c)
	} else if c.Status == stReading {
		s.st.mu.Unlock()
		return "", i18n.T(lang, "e.busy")
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 45*time.Minute)
	c.Status, c.ErrKey, c.ErrArg, c.cancel = stReading, "", "", rcancel
	c.Prog = &collect.Progress{Running: true, Started: time.Now()}
	prog := c.Prog
	data := &model.Cluster{ID: c.ID, Label: c.Label, Role: c.Role}
	s.st.mu.Unlock()

	go func() {
		defer rcancel()
		err := collect.Collect(rctx, client, data, collect.Options{OwnMACs: s.cfg.OwnMACs}, prog)
		client = nil
		s.st.mu.Lock()
		defer s.st.mu.Unlock()
		prog.Running, prog.Ended = false, time.Now()
		if s.st.find(c.ID) == nil {
			return // removed or wiped while reading
		}
		var re *collect.RightsError
		switch {
		case errors.As(err, &re):
			c.Status, c.ErrKey, c.ErrArg = stFailed, "e.rights_read", strings.Join(re.Missing, ", ")
			return
		case err != nil:
			c.Status, c.ErrKey, c.ErrArg = stFailed, "prog.failed", scrubErr(err)
			return
		}
		c.Data = data
		if o := s.st.duplicateOf(c); o != nil {
			c.Data, c.Status, c.ErrKey, c.ErrArg = nil, stFailed, "e.duplicate", o.Label
			return
		}
		c.Status = stDone
		s.st.applyChoices(c)
	}()
	return c.ID, ""
}

// scrubErr keeps error text free of addresses for the page.
func scrubErr(err error) string {
	var ne *pve.NetError
	if errors.As(err, &ne) {
		return ne.Error()
	}
	return err.Error()
}

type clusterData struct {
	clusterRow
	RoleKey                string
	Endpoint, TokenID, Err string
	Warnings               []string
	Privs                  []string
	Storages               int
	Summary                string
	NodeList               []nodeView
	StorageList            []storageView
	GuestList              []guestView
	MoreGuests             int
}

type nodeView struct {
	Name, CPU, Bridges string
	Online             bool
	Threads            int
	Mem, MemUsed       float64
}

type storageView struct {
	Name, Type  string
	Shared      bool
	Nodes       int
	Total, Used float64
}

type guestView struct {
	VMID                    int
	Name, Type, Node, State string
	VCPUs                   int
	Mem, Size               float64
}

func (s *Server) clusterPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "ov.clusters")
	s.st.mu.Lock()
	c := s.st.find(r.PathValue("id"))
	if c == nil {
		s.st.mu.Unlock()
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	d := clusterData{Endpoint: c.Endpoint, TokenID: c.TokenID, RoleKey: c.Role}
	for _, row := range s.rows(p.Lang) {
		if row.ID == c.ID {
			d.clusterRow = row
		}
	}
	if c.ErrKey != "" {
		d.Err = i18n.F(p.Lang, c.ErrKey, c.ErrArg)
	}
	if c.Data != nil {
		d.Warnings = append([]string(nil), c.Data.Warnings...)
		d.Privs = report.ExtraPrivileges(c.Data.TokenPrivileges)
		names := map[string]bool{}
		for _, st := range c.Data.Storages {
			names[st.Name] = true // a local storage is listed once per node
		}
		d.Storages = len(names)
		d.Summary = i18n.F(p.Lang, "prog.summary", len(c.Data.Nodes), len(c.Data.Guests), d.Storages)
		// What was found, so a DR site's details can be checked before the report.
		for _, n := range c.Data.Nodes {
			var br []string
			for _, b := range n.Bridges {
				br = append(br, b.Name)
			}
			d.NodeList = append(d.NodeList, nodeView{Name: n.Name, CPU: report.CPUName(n.CPUModel), Bridges: strings.Join(br, ", "),
				Online: n.Online, Threads: n.Threads, Mem: float64(n.MemTotal), MemUsed: float64(n.MemUsed)})
		}
		for _, st := range report.MergeStorages(c.Data.Storages) {
			d.StorageList = append(d.StorageList, storageView{Name: st.Name, Type: st.Type, Shared: st.Shared, Nodes: len(st.Nodes),
				Total: float64(st.Total), Used: float64(st.Used)})
		}
		for _, g := range c.Data.Guests {
			if len(d.GuestList) == 500 {
				d.MoreGuests++
				continue
			}
			state := g.Status
			if state == "running" || state == "stopped" {
				state = i18n.T(p.Lang, "state."+state)
			}
			if g.Template {
				state = i18n.T(p.Lang, "flag.template")
			}
			d.GuestList = append(d.GuestList, guestView{VMID: g.VMID, Name: g.Name, Type: i18n.T(p.Lang, "type."+g.Type), Node: g.Node,
				State: state, VCPUs: g.VCPUs, Mem: float64(g.MemBytes), Size: float64(g.ProvisionedBytes)})
		}
	}
	s.st.mu.Unlock()
	p.Title = i18n.F(p.Lang, "prog.title", d.Label)
	p.D = d
	s.render(w, "cluster", p)
}

func (s *Server) progress(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	s.st.mu.Lock()
	c := s.st.find(r.PathValue("id"))
	out := map[string]any{"status": "gone"}
	if c != nil {
		out["status"] = c.Status
		if c.Prog != nil {
			snap := c.Prog.Snapshot()
			pct := 0
			if snap.Total > 0 {
				pct = snap.Done * 100 / snap.Total
			}
			if snap.Stage == "details" {
				pct = 10 + pct*90/100
			} else {
				pct = pct / 10
			}
			out["pct"] = pct
			out["stage"] = i18n.T(s.lang(cs), "prog."+snap.Stage)
		}
	}
	s.st.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) againPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "overview", "prog.again")
	s.st.mu.Lock()
	c := s.st.find(r.PathValue("id"))
	var ep, tokenID, label, role string
	var pin []byte
	if c != nil {
		ep, tokenID, label, role, pin = c.Endpoint, c.TokenID, c.Label, c.Role, c.Pin
	}
	s.st.mu.Unlock()
	if c == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	secret := strings.TrimSpace(r.PostForm.Get("secret"))
	if err := pve.ValidToken(tokenID, secret); err != nil {
		s.flash(cs, "e.secret")
		http.Redirect(w, r, "/clusters/"+c.ID, http.StatusSeeOther)
		return
	}
	_, msg := s.start(r.Context(), p.Lang, c.ID, label, role, ep, tokenID, secret, pin)
	if msg != "" {
		s.sess.mu.Lock()
		cs.se.flash = msg
		s.sess.mu.Unlock()
	}
	http.Redirect(w, r, "/clusters/"+c.ID, http.StatusSeeOther)
}

func (s *Server) removePost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	s.st.mu.Lock()
	id := r.PathValue("id")
	for i, c := range s.st.clusters {
		if c.ID != id {
			continue
		}
		if c.cancel != nil {
			c.cancel()
		}
		s.st.clusters = append(s.st.clusters[:i], s.st.clusters[i+1:]...)
		for k := range s.st.choices {
			if strings.HasPrefix(k, id+"/") {
				delete(s.st.choices, k)
			}
		}
		var keep []string
		for _, n := range s.st.target.Nodes {
			if !strings.HasPrefix(n, id+":") {
				keep = append(keep, n)
			}
		}
		s.st.target.Nodes = keep
		break
	}
	s.st.mu.Unlock()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------- guests ----------

type guestRow struct {
	Key, Cluster, Name, Type, Node, Flags, Group, Search string
	VMID, Tier, VCPUs                                    int
	Protect, UsedEst                                     bool
	Mem, Prov, Used, Daily                               float64
}

// siteRows are the guests of one cluster, under a heading with its role.
type siteRows struct {
	Label, Role string
	Rows        []guestRow
}

type guestsData struct {
	Sites    []siteRows
	Rows     int
	Chosen   int
	Total    int
	Clusters int
	Both     bool // guests of a DR site are listed too
}

func guestKey(clusterID string, g *model.Guest) string {
	return clusterID + "_" + strings.ReplaceAll(g.ID, "/", "_")
}

// guestClusters are the read clusters whose guests can be chosen: production first,
// then DR sites, whose guests would be protected back to production.
func (s *State) guestClusters() []*cluster {
	var out []*cluster
	for _, role := range []string{model.RoleProduction, model.RoleDR} {
		for _, c := range s.clusters {
			if c.Status == stDone && c.Data != nil && c.Role == role {
				out = append(out, c)
			}
		}
	}
	return out
}

func (s *Server) guestsPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "guests", "g.title")
	var d guestsData
	s.st.mu.Lock()
	for _, c := range s.st.guestClusters() {
		if c.Role == model.RoleProduction {
			d.Clusters++
		} else {
			d.Both = true
		}
		site := siteRows{Label: c.Label, Role: i18n.T(p.Lang, "role."+c.Role)}
		for i := range c.Data.Guests {
			g := &c.Data.Guests[i]
			if g.Template {
				continue
			}
			var fl []string
			for _, f := range g.Flags {
				fl = append(fl, i18n.T(p.Lang, "flag."+f))
			}
			row := guestRow{Key: guestKey(c.ID, g), Cluster: c.Label, Name: g.Name, Type: i18n.T(p.Lang, "type."+g.Type), Node: g.Node,
				Flags: strings.Join(fl, ", "), Group: g.Group, VMID: g.VMID, Tier: g.Tier, VCPUs: g.VCPUs, Protect: g.Protect,
				Mem: float64(g.MemBytes), Prov: float64(g.ProvisionedBytes), Used: float64(g.UsedBytesEst), Daily: g.DailyWriteBytes(),
				UsedEst: g.UsedIsEstimate()}
			row.Search = strings.ToLower(strings.Join([]string{strconv.Itoa(g.VMID), g.Name, c.Label, g.Node, row.Type, row.Flags, g.Group, g.Pool, g.Tags}, " "))
			site.Rows = append(site.Rows, row)
			d.Total++
			if g.Protect {
				d.Chosen++
			}
		}
		if len(site.Rows) > 0 {
			d.Sites = append(d.Sites, site)
			d.Rows += len(site.Rows)
		}
	}
	s.st.mu.Unlock()
	p.D = d
	s.render(w, "guests", p)
}

// guestsPost saves the choices, says so with the count, and moves on to the
// questions. A group name that cannot be used keeps the page open and names it.
func (s *Server) guestsPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	shown := map[string]bool{}
	for _, k := range r.PostForm["g"] {
		shown[k] = true
	}
	var bad []string
	chosen, total := 0, 0
	s.st.mu.Lock()
	for _, c := range s.st.guestClusters() {
		for i := range c.Data.Guests {
			g := &c.Data.Guests[i]
			if g.Template {
				continue
			}
			k := guestKey(c.ID, g)
			if shown[k] {
				tier, _ := strconv.Atoi(r.PostForm.Get("t_" + k))
				if tier < 1 || tier > 3 {
					tier = 2
				}
				group := strings.TrimSpace(r.PostForm.Get("grp_" + k))
				if group != "" && (utf8.RuneCountInString(group) > 40 || !labelOK.MatchString(group)) {
					bad = append(bad, fmt.Sprintf("%s (%d)", g.Name, g.VMID))
					group = g.Group // keep what was saved before
				}
				g.Protect, g.Tier, g.Group = r.PostForm.Get("p_"+k) == "1", tier, group
				s.st.choices[c.ID+"/"+g.ID] = choice{Protect: g.Protect, Tier: tier, Group: group}
			}
			total++
			if g.Protect {
				chosen++
			}
		}
	}
	s.st.mu.Unlock()
	if len(bad) > 0 {
		s.flashError(cs, i18n.F(s.lang(cs), "g.bad_group", strings.Join(bad, ", ")))
		http.Redirect(w, r, "/guests", http.StatusSeeOther)
		return
	}
	s.flashText(cs, i18n.F(s.lang(cs), "g.saved", chosen, total))
	http.Redirect(w, r, "/questions", http.StatusSeeOther)
}

// ---------- questions ----------

var complianceOpts = []string{"ISO 27001", "SOC 2", "NIS2", "DORA", "PCI DSS", "HIPAA", "GDPR", "FISC", "ISMS-P"}
var toolOpts = []string{"Proxmox Backup Server", "Proxmox VE replication", "Veeam", "NAKIVO", "Vinchin", "Commvault", "Bacula", "array", "none"}

type questionsData struct {
	A          model.Answers
	Compliance []string
	Tools      []string
	OtherRules string
	AllRules   bool // every listed rule is ticked
	// RepoState is the repository choice to show: exists, planned or none yet.
	RepoState   string
	RepoChoices []repoOpt
}

// repoOpt is a storage the repository can live on, as the questions page lists it.
type repoOpt struct {
	Key, Text string
	On        bool
}

// repoOpts lists the storages Discover found that can hold the repository.
func repoOpts(p page, rep *model.Report, chosen string) []repoOpt {
	var out []repoOpt
	for _, c := range sizing.RepoChoices(rep) {
		typ := p.T("rtype." + c.Type)
		text := p.F("repo.choice_nofree", c.ClusterLabel, c.Storage, typ)
		if c.Free >= 0 {
			text = p.F("repo.choice", c.ClusterLabel, c.Storage, typ, fmtBytesWeb(c.Free))
		}
		out = append(out, repoOpt{Key: c.Key, Text: text, On: c.Key == chosen})
	}
	return out
}

func newQuestionsData(a model.Answers, choices []repoOpt) questionsData {
	d := questionsData{A: a, Compliance: complianceOpts, Tools: toolOpts, OtherRules: otherRules(a.Compliance), AllRules: true,
		RepoState: a.RepoState, RepoChoices: choices}
	if d.RepoState == "" && (a.Repository != "" || a.RepoFreeTB > 0) {
		d.RepoState = sizing.RepoPlanned
	}
	for _, c := range complianceOpts {
		found := false
		for _, x := range a.Compliance {
			found = found || x == c
		}
		d.AllRules = d.AllRules && found
	}
	return d
}

func (s *Server) questionsPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "questions", "q.title")
	s.st.mu.Lock()
	a := s.st.answers
	rep := s.st.snapshot()
	s.st.mu.Unlock()
	p.D = newQuestionsData(a, repoOpts(p, rep, a.RepoStorage))
	s.render(w, "questions", p)
}

func otherRules(c []string) string {
	known := map[string]bool{}
	for _, k := range complianceOpts {
		known[k] = true
	}
	var other []string
	for _, x := range c {
		if !known[x] {
			other = append(other, x)
		}
	}
	return strings.Join(other, ", ")
}

func clip(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' {
			return ' '
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

func oneOf(v string, allowed ...string) string {
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return ""
}

func (s *Server) questionsPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "questions", "q.title")
	f := r.PostForm
	a := model.Answers{
		Company: clip(f.Get("company"), 120), Contact: clip(f.Get("contact"), 120), Email: clip(f.Get("email"), 160),
		Phone: clip(f.Get("phone"), 40), Country: clip(f.Get("country"), 60),
		DRSite:   oneOf(f.Get("dr_site"), "existing", "planned", "none"),
		RTOTier1: oneOf(f.Get("rto1"), "15m", "1h", "4h", "24h", "unsure"),
		RTOTier2: oneOf(f.Get("rto2"), "15m", "1h", "4h", "24h", "unsure"),
		RTOTier3: oneOf(f.Get("rto3"), "15m", "1h", "4h", "24h", "unsure"),
		ReIP:     oneOf(f.Get("reip"), "yes", "no", "unsure"), SimFrequency: oneOf(f.Get("sim"), "monthly", "quarterly", "yearly", "unsure"),
		Repository: oneOf(f.Get("repo"), "nfs", "iscsi", "fc", "unsure"), OtherTools: clip(f.Get("tools_other"), 200), Notes: clip(f.Get("notes"), 2000),
	}
	if f.Get("compliance_all") == "1" {
		a.Compliance = append(a.Compliance, complianceOpts...)
	} else {
		for _, c := range f["compliance"] {
			if oneOf(c, complianceOpts...) != "" {
				a.Compliance = append(a.Compliance, c)
			}
		}
	}
	for _, o := range strings.Split(clip(f.Get("compliance_other"), 200), ",") {
		if o = strings.TrimSpace(o); o != "" {
			a.Compliance = append(a.Compliance, o)
		}
	}
	for _, t := range f["tools"] {
		if oneOf(t, toolOpts...) != "" {
			a.CurrentTools = append(a.CurrentTools, t)
		}
	}
	var bad []string
	num := func(field, labelKey string, max float64) float64 {
		v := strings.TrimSpace(strings.ReplaceAll(f.Get(field), ",", ""))
		if v == "" {
			return 0
		}
		x, err := strconv.ParseFloat(v, 64)
		if err != nil || x < 0 || x > max {
			bad = append(bad, p.T(labelKey))
			return 0
		}
		return x
	}
	a.LinkMbps = num("link", "q.link", 1e6)
	a.DistanceKm = num("distance", "q.distance", 40000)
	s.st.mu.Lock()
	rep := s.st.snapshot()
	s.st.mu.Unlock()
	choices := repoOpts(p, rep, f.Get("repo_storage"))
	var repoErr bool
	a.RepoState = oneOf(f.Get("repo_state"), sizing.RepoExists, sizing.RepoPlanned)
	if a.RepoState == sizing.RepoExists {
		// The storage it lives on is read, not typed: keep only a storage Discover found.
		a.Repository = ""
		for _, c := range choices {
			if c.Key == f.Get("repo_storage") {
				a.RepoStorage = c.Key
			}
		}
		repoErr = a.RepoStorage == ""
	} else {
		a.RepoFreeTB = num("repo_free", "q.repo_free", 1e6)
		if a.RepoState == "" && (a.Repository != "" || a.RepoFreeTB > 0) {
			a.RepoState = sizing.RepoPlanned
		}
	}
	a.ArchiveMonthly = int(num("monthly", "q.monthly", sizing.MaxMonthly))
	a.ArchiveYearly = int(num("yearly", "q.yearly", sizing.MaxYearly))
	var errs []string
	if a.Email != "" {
		if m, err := mail.ParseAddress(a.Email); err != nil || m.Address != a.Email {
			errs = append(errs, p.T("q.err_email"))
		}
	}
	if len(bad) > 0 {
		errs = append(errs, p.F("q.err_number", strings.Join(bad, ", ")))
	}
	if repoErr {
		errs = append(errs, p.T("e.repo_storage"))
	}
	s.st.mu.Lock()
	s.st.answers = a
	s.st.mu.Unlock()
	if len(errs) > 0 {
		p.Error = strings.Join(errs, " ")
		p.D = newQuestionsData(a, repoOpts(p, rep, a.RepoStorage))
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "questions", p)
		return
	}
	s.flash(cs, "q.saved")
	http.Redirect(w, r, "/report", http.StatusSeeOther)
}

// ---------- report ----------

// repoSub is the line under the repository tile: the storage it lives on when it
// exists now, the planned kind, or the kinds it can be.
func repoSub(info sizing.RepoInfo, T func(string) string) string {
	switch {
	case info.Found != nil:
		return info.Found.Storage + " · " + T("rtype."+info.Found.Type)
	case info.Kind != "" && info.Kind != "unsure":
		return T("repo." + info.Kind)
	}
	return "NFS · iSCSI · FC"
}

type tile struct {
	Label, Value, Sub, Class string
}

type reportData struct {
	Todo        []string
	Mode        string
	Nodes       []nodeOpt
	HasDR       bool
	Basis       string
	RepLang     string
	Anon        bool
	Tiles       []tile
	Checks      []tile
	ShowSummary bool
}

func (s *Server) reportData(lang string) reportData {
	d := reportData{Mode: s.st.target.Mode, Basis: s.st.basis, RepLang: s.st.repLang, Anon: s.st.anon}
	if d.RepLang == "" {
		d.RepLang = lang
	}
	for _, k := range s.st.todo() {
		d.Todo = append(d.Todo, i18n.T(lang, k))
	}
	on := map[string]bool{}
	for _, n := range s.st.target.Nodes {
		on[n] = true
	}
	for _, n := range s.st.prodNodes() {
		n.On = on[n.Key]
		d.Nodes = append(d.Nodes, n)
	}
	for _, c := range s.st.clusters {
		if c.Role == model.RoleDR && c.Status == stDone {
			d.HasDR = true
		}
	}
	rep := s.st.snapshot()
	if len(rep.Clusters) == 0 {
		return d
	}
	d.ShowSummary = true
	plan := sizing.MakePlan(rep)
	wl, st := plan.Work, plan.Store
	T := func(k string) string { return i18n.T(lang, k) }
	status := plan.Overall()
	siteText := T("fit." + status)
	if !plan.Both() && plan.Dirs[0].Fit.Mode == "none" {
		siteText = T("fit.none")
	}
	avgSub := T("p.avg")
	if plan.Both() {
		avgSub = T("p.busier")
	}
	d.Tiles = []tile{
		{T("tile.guests"), strconv.Itoa(wl.Guests), fmt.Sprintf("%d VM · %d CT", wl.VMs, wl.Containers), ""},
		{T("tile.data"), fmtBytesWeb(st.Data), T("basis." + rep.SizingBasis), ""},
		{T("tile.change"), fmtBytesWeb(st.Daily), i18n.F(lang, "p.pct_of_data", fmtPctWeb(st.ChangePct)), ""},
		{T("tile.avg"), fmtMbpsWeb(plan.AvgMbps), avgSub, ""},
		{T("tile.peak"), fmtMbpsWeb(plan.PeakMbps), T("p.peak"), ""},
		{T("tile.dr"), fmtBytesWeb(st.Target), T("p.storage_types"), ""},
		{T("tile.repo"), fmtBytesWeb(st.Share), repoSub(sizing.Repo(rep), T), ""},
		{T("tile.total"), fmtBytesWeb(st.Total), i18n.F(lang, "p.ratio_total", st.Ratio), ""},
		{T("tile.site"), siteText, drLabels(rep), "fit-" + status},
	}
	for _, dir := range plan.Dirs {
		prefix := ""
		if plan.Both() {
			prefix = strings.Join(dir.FromSites, ", ") + " → " + strings.Join(dir.ToSites, ", ") + ": "
		}
		for _, c := range dir.Fit.Checks {
			d.Checks = append(d.Checks, tile{Label: prefix + T("chk."+c.Key), Value: T("fit." + c.Status), Class: "fit-" + c.Status})
		}
	}
	return d
}

// drLabels names the DR sites that were added.
func drLabels(r *model.Report) string {
	var names []string
	for _, c := range r.Clusters {
		if c.Role == model.RoleDR {
			names = append(names, c.Label)
		}
	}
	return strings.Join(names, ", ")
}

func (s *Server) reportPage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "report", "r.title")
	s.st.mu.Lock()
	p.D = s.reportData(p.Lang)
	s.st.mu.Unlock()
	s.render(w, "report", p)
}

func (s *Server) reportPost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "report", "r.title")
	f := r.PostForm
	s.st.mu.Lock()
	if m := oneOf(f.Get("mode"), "cluster", "nodes", "none"); m != "" {
		s.st.target.Mode = m
	}
	valid := map[string]bool{}
	for _, n := range s.st.prodNodes() {
		valid[n.Key] = true
	}
	s.st.target.Nodes = nil
	for _, n := range f["nodes"] {
		if valid[n] {
			s.st.target.Nodes = append(s.st.target.Nodes, n)
		}
	}
	sort.Strings(s.st.target.Nodes)
	if b := oneOf(f.Get("basis"), "used", "provisioned"); b != "" {
		s.st.basis = b
	}
	s.st.repLang = i18n.Norm(f.Get("rep_lang"))
	s.st.anon = f.Get("anon") == "1"
	todo := s.st.todo()
	rep := s.st.snapshot()
	repLang := s.st.repLang
	s.st.mu.Unlock()

	if f.Get("action") != "pdf" {
		s.flash(cs, "saved")
		http.Redirect(w, r, "/report", http.StatusSeeOther)
		return
	}
	if len(todo) > 0 {
		http.Redirect(w, r, "/report", http.StatusSeeOther)
		return
	}
	now := s.now()
	pdf, err := report.Build(rep, report.Options{Lang: repLang, Version: s.cfg.Version, Now: now})
	if err != nil {
		log.Printf("report: %v", err)
		p.Error = p.F("e.report", err.Error())
		s.st.mu.Lock()
		p.D = s.reportData(p.Lang)
		s.st.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		s.render(w, "report", p)
		return
	}
	name := "KVMDR Discover " + rep.Answers.Company + " " + now.UTC().Format("2006-01-02") + ".pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", contentDisposition(name))
	w.Header().Set("Content-Length", strconv.Itoa(len(pdf)))
	_, _ = w.Write(pdf)
}

// contentDisposition offers an ASCII file name and the full UTF-8 one.
func contentDisposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_':
			return r
		case r == ' ':
			return '_'
		}
		return -1
	}, name)
	for strings.Contains(ascii, "__") {
		ascii = strings.ReplaceAll(ascii, "__", "_")
	}
	if ascii == "" || ascii == ".pdf" {
		ascii = "KVMDR_Discover.pdf"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}

// ---------- wipe ----------

func (s *Server) wipePage(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	p := s.authPage(r, cs, "", "w.title")
	s.render(w, "wipe", p)
}

func (s *Server) wipePost(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	lang := s.lang(cs)
	s.st.mu.Lock()
	s.st.wipe()
	s.st.mu.Unlock()
	s.sess.dropAll()
	setCookie(w, "", -1)
	http.Redirect(w, r, "/login?wiped=1&lang="+lang, http.StatusSeeOther)
}

// ---------- number formats for pages ----------

func fmtBytesWeb(b float64) string {
	switch {
	case b <= 0:
		return "0 GB"
	case b >= 100e12:
		return fmt.Sprintf("%.0f TB", b/1e12)
	case b >= 1e12:
		return fmt.Sprintf("%.1f TB", b/1e12)
	case b >= 10e9:
		return fmt.Sprintf("%.0f GB", b/1e9)
	case b >= 1e9:
		return fmt.Sprintf("%.1f GB", b/1e9)
	}
	return fmt.Sprintf("%.0f MB", b/1e6)
}

func fmtGiBWeb(b float64) string {
	g := b / (1 << 30)
	if g >= 10 {
		return fmt.Sprintf("%.0f GiB", g)
	}
	return fmt.Sprintf("%.1f GiB", g)
}

func fmtMbpsWeb(v float64) string {
	switch {
	case v >= 1000:
		return fmt.Sprintf("%.1f Gbps", v/1000)
	case v >= 10:
		return fmt.Sprintf("%.0f Mbps", v)
	}
	return fmt.Sprintf("%.1f Mbps", v)
}

func fmtPctWeb(v float64) string {
	if v >= 10 || v == 0 {
		return fmt.Sprintf("%.0f%%", v)
	}
	return fmt.Sprintf("%.1f%%", v)
}
