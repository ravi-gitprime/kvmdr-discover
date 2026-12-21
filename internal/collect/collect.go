// Package collect reads one Proxmox VE cluster through the read only API client
// and turns it into the model the report is built from.
package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
)

// Progress is shared with the web page while a collection runs.
type Progress struct {
	mu      sync.Mutex
	Stage   string
	Done    int
	Total   int
	Running bool
	Err     string
	Started time.Time
	Ended   time.Time
}

func (p *Progress) set(stage string, done, total int) {
	p.mu.Lock()
	p.Stage, p.Done, p.Total = stage, done, total
	p.mu.Unlock()
}

func (p *Progress) step() {
	p.mu.Lock()
	p.Done++
	p.mu.Unlock()
}

// Snapshot returns a copy safe to read without the lock.
func (p *Progress) Snapshot() Progress {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Progress{Stage: p.Stage, Done: p.Done, Total: p.Total, Running: p.Running, Err: p.Err, Started: p.Started, Ended: p.Ended}
}

// Options tune a collection run.
type Options struct {
	Workers int      // parallel API calls, default 8
	OwnMACs []string // MAC addresses of the machine running Discover, to find its own guest
}

// Required are the rights reading needs on / with Propagate. The PVEAuditor role has them.
var Required = []string{"Sys.Audit", "VM.Audit", "Datastore.Audit"}

// RightsError means the token signed in but cannot read everything.
type RightsError struct {
	Missing []string // privileges, or the path that was refused
}

func (e *RightsError) Error() string {
	return "the token is missing " + strings.Join(e.Missing, ", ") + " on /; give it the PVEAuditor role on / with Propagate"
}

var permFailed = regexp.MustCompile(`\(([^,()]+), ([A-Za-z.]+)\)`)

// rightsFrom turns a 401 or 403 met while reading into a RightsError.
func rightsFrom(err error) *RightsError {
	var ae *pve.APIError
	if errors.As(err, &ae) {
		if m := permFailed.FindStringSubmatch(ae.Msg); m != nil {
			return &RightsError{Missing: []string{m[2]}}
		}
		return &RightsError{Missing: []string{ae.Path}}
	}
	return &RightsError{Missing: []string{err.Error()}}
}

// CheckRights lists the token's privileges and the ones reading needs but lacks.
func CheckRights(ctx context.Context, c *pve.Client) (have, missing []string, err error) {
	var perms map[string]map[string]num
	if err := c.Get(ctx, "/access/permissions", nil, &perms); err != nil {
		return nil, nil, err
	}
	set := map[string]bool{}
	for _, privs := range perms {
		for p := range privs { // a listed privilege is granted; the value is the propagate flag
			set[p] = true
		}
	}
	for p := range set {
		have = append(have, p)
	}
	sort.Strings(have)
	root := perms["/"]
	for _, p := range Required {
		if v, ok := root[p]; !ok || v == 0 {
			missing = append(missing, p)
		}
	}
	return have, missing, nil
}

type resource struct {
	ID         string  `json:"id"`
	Type       string  `json:"type"`
	Node       string  `json:"node"`
	Status     string  `json:"status"`
	Name       string  `json:"name"`
	VMID       int     `json:"vmid"`
	Template   num     `json:"template"`
	MaxCPU     float64 `json:"maxcpu"`
	MaxMem     float64 `json:"maxmem"`
	Mem        float64 `json:"mem"`
	Disk       float64 `json:"disk"`
	MaxDisk    float64 `json:"maxdisk"`
	Pool       string  `json:"pool"`
	Tags       string  `json:"tags"`
	HAState    string  `json:"hastate"`
	Storage    string  `json:"storage"`
	PluginType string  `json:"plugintype"`
	Content    string  `json:"content"`
	Shared     num     `json:"shared"`
}

// num accepts 0/1 numbers or JSON booleans, as Proxmox is not consistent.
type num int

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	switch s {
	case "true":
		*n = 1
	case "false", "null", "":
		*n = 0
	default:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		*n = num(f)
	}
	return nil
}

// Collect reads the whole cluster. It never sends anything but GET requests.
// A token that cannot read everything stops the read: a half read cluster would
// make a wrong report.
func Collect(ctx context.Context, c *pve.Client, cl *model.Cluster, opt Options, prog *Progress) error {
	if opt.Workers <= 0 {
		opt.Workers = 8
	}
	warn := func(format string, a ...any) {
		if len(cl.Warnings) < 200 {
			cl.Warnings = append(cl.Warnings, scrubAddrs(fmt.Sprintf(format, a...)))
		}
	}
	own := map[string]bool{}
	for _, m := range opt.OwnMACs {
		own[strings.ToLower(m)] = true
	}
	prog.set("overview", 0, 6)

	var ver struct {
		Version string `json:"version"`
		Release string `json:"release"`
	}
	if err := c.Get(ctx, "/version", nil, &ver); err != nil {
		if pve.IsUnauthorized(err) {
			return fmt.Errorf("the token was refused; check the token ID and the secret")
		}
		if pve.IsDenied(err) {
			return rightsFrom(err)
		}
		return err
	}
	cl.Version = ver.Version
	major, _ := strconv.Atoi(strings.SplitN(ver.Version, ".", 2)[0])
	prog.step()

	// The token must read the whole cluster. Anything beyond Audit is worth a warning.
	have, missing, err := CheckRights(ctx, c)
	if err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		return fmt.Errorf("cannot read the token's rights: %w", err)
	}
	if len(missing) > 0 {
		return &RightsError{Missing: missing}
	}
	cl.TokenPrivileges = have
	prog.step()

	var cstatus []struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Quorate num    `json:"quorate"`
		Online  num    `json:"online"`
	}
	if err := c.Get(ctx, "/cluster/status", nil, &cstatus); err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		warn("cluster status: %v", err)
	}
	online := map[string]bool{}
	clustered := false
	for _, s := range cstatus {
		switch s.Type {
		case "cluster":
			clustered = true
			cl.Name = s.Name
			q := s.Quorate != 0
			cl.Quorate = &q
		case "node":
			online[s.Name] = s.Online != 0
		}
	}
	prog.step()

	var res []resource
	if err := c.Get(ctx, "/cluster/resources", nil, &res); err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		return fmt.Errorf("cannot list cluster resources: %w", err)
	}
	prog.step()

	// Storage definitions tell us which storages are shared.
	var stdefs []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Shared  num    `json:"shared"`
		Content string `json:"content"`
	}
	if err := c.Get(ctx, "/storage", nil, &stdefs); err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		warn("storage list: %v", err)
	}
	sharedDef := map[string]bool{}
	typeDef := map[string]string{}
	for _, d := range stdefs {
		sharedDef[d.Storage] = d.Shared != 0
		typeDef[d.Storage] = d.Type
	}
	prog.step()

	// Nodes, storages and guests from the resource list.
	storages := map[string]*model.Storage{}
	var guests []*model.Guest
	rootUsed := map[*model.Guest]uint64{}
	for _, r := range res {
		switch r.Type {
		case "node":
			n := model.Node{
				Name:     r.Node,
				Online:   r.Status == "online",
				Threads:  int(r.MaxCPU),
				MemTotal: uint64(r.MaxMem),
				MemUsed:  uint64(r.Mem),
			}
			if v, ok := online[r.Node]; ok {
				n.Online = v && r.Status != "offline"
			}
			cl.Nodes = append(cl.Nodes, n)
		case "storage":
			if r.Status != "" && r.Status != "available" {
				continue
			}
			typ := r.PluginType
			if typ == "" {
				typ = typeDef[r.Storage]
			}
			shared := r.Shared != 0 || sharedDef[r.Storage]
			key := r.Storage
			if !shared {
				key = r.Storage + "@" + r.Node
			}
			s := storages[key]
			if s == nil {
				s = &model.Storage{Name: r.Storage, Type: typ, Shared: shared, Content: r.Content}
				storages[key] = s
			}
			s.Nodes = append(s.Nodes, r.Node)
			// every node reports the same size for a shared storage
			s.Total, s.Used = uint64(r.MaxDisk), uint64(r.Disk)
		case "qemu", "lxc":
			g := &model.Guest{
				ID:       r.ID,
				VMID:     r.VMID,
				Type:     r.Type,
				Name:     r.Name,
				Node:     r.Node,
				Status:   r.Status,
				Template: r.Template != 0,
				Pool:     r.Pool,
				Tags:     r.Tags,
				VCPUs:    int(math.Round(r.MaxCPU)),
				MemBytes: uint64(r.MaxMem),
				HAState:  r.HAState,
				Tier:     2,
			}
			g.Protect = !g.Template
			if r.Type == "lxc" && r.Disk > 0 {
				rootUsed[g] = uint64(r.Disk) // used space of the root volume, from inside the container
			}
			guests = append(guests, g)
		}
	}
	sort.Slice(cl.Nodes, func(i, j int) bool { return cl.Nodes[i].Name < cl.Nodes[j].Name })
	if cl.Name == "" && len(cl.Nodes) == 1 {
		cl.Name = cl.Nodes[0].Name // standalone host
	}
	cl.Standalone = !clustered && len(cl.Nodes) == 1
	storageType := func(name string) string {
		if t := typeDef[name]; t != "" {
			return t
		}
		for _, s := range storages {
			if s.Name == name {
				return s.Type
			}
		}
		return ""
	}
	nodeOnline := map[string]bool{}
	for _, n := range cl.Nodes {
		nodeOnline[n.Name] = n.Online
	}

	// Jobs and HA. The token has Sys.Audit on /, so a refusal here is a real gap.
	var backups []struct {
		ID        string `json:"id"`
		Enabled   *num   `json:"enabled"`
		Schedule  string `json:"schedule"`
		Starttime string `json:"starttime"`
		Dow       string `json:"dow"`
		Storage   string `json:"storage"`
		All       num    `json:"all"`
		VMID      string `json:"vmid"`
		Pool      string `json:"pool"`
		Mode      string `json:"mode"`
	}
	if err := c.Get(ctx, "/cluster/backup", nil, &backups); err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		warn("backup jobs: %v", err)
	}
	for _, b := range backups {
		sel := "all"
		switch {
		case b.All == 0 && b.VMID != "":
			sel = b.VMID
		case b.All == 0 && b.Pool != "":
			sel = "pool " + b.Pool
		}
		sched := b.Schedule
		if sched == "" && b.Starttime != "" {
			sched = strings.TrimSpace(b.Dow + " " + b.Starttime)
		}
		cl.BackupJobs = append(cl.BackupJobs, model.BackupJob{
			ID: b.ID, Enabled: b.Enabled == nil || *b.Enabled != 0, Schedule: sched,
			Storage: b.Storage, Selection: sel, Mode: b.Mode,
		})
	}
	var repl []struct {
		ID       string `json:"id"`
		Guest    num    `json:"guest"`
		Target   string `json:"target"`
		Schedule string `json:"schedule"`
		Disable  num    `json:"disable"`
	}
	if err := c.Get(ctx, "/cluster/replication", nil, &repl); err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		warn("replication jobs: %v", err)
	}
	for _, r := range repl {
		sched := r.Schedule
		if sched == "" {
			sched = "*/15"
		}
		cl.Replication = append(cl.Replication, model.ReplJob{ID: r.ID, Guest: int(r.Guest), Target: r.Target, Schedule: sched, Disabled: r.Disable != 0})
	}
	var ha []struct {
		SID   string `json:"sid"`
		State string `json:"state"`
		Group string `json:"group"`
	}
	if err := c.Get(ctx, "/cluster/ha/resources", nil, &ha); err != nil {
		if pve.IsForbidden(err) {
			return rightsFrom(err)
		}
		warn("HA resources: %v", err)
	}
	for _, h := range ha {
		cl.HA = append(cl.HA, model.HAResource{SID: h.SID, State: h.State, Group: h.Group})
	}
	if len(ha) > 0 {
		if err := readHARules(ctx, c, cl); err != nil {
			if pve.IsForbidden(err) {
				return rightsFrom(err)
			}
			warn("HA rules: %v", err)
		}
	}
	prog.step()

	// Ceph, only if the cluster runs it.
	collectCeph(ctx, c, cl, storages)

	// Per node and per guest calls, in parallel.
	total := 2*len(cl.Nodes) + 3*len(guests)
	prog.set("details", 0, total)

	type job func()
	jobs := make(chan job)
	var wg sync.WaitGroup
	for i := 0; i < opt.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				j()
			}
		}()
	}
	var mu sync.Mutex
	var denied error // the first refusal met while reading; it stops the read
	deny := func(err error) {
		mu.Lock()
		if denied == nil {
			denied = rightsFrom(err)
		}
		mu.Unlock()
	}
	type hist struct {
		avg, max         []float64
		avgT, maxT       []int64
		avgStep, maxStep float64
	}
	hists := map[*model.Guest]*hist{}
	for _, g := range guests {
		hists[g] = &hist{}
	}
	guestUsed := map[*model.Guest]uint64{}
	agentOK := map[*model.Guest]bool{}

	send := func(j job) bool {
		select {
		case jobs <- j:
			return true
		case <-ctx.Done():
			return false
		}
	}

	for i := range cl.Nodes {
		n := &cl.Nodes[i]
		if !n.Online {
			prog.step()
			prog.step()
			continue
		}
		if !send(func() {
			defer prog.step()
			var st struct {
				CPUInfo struct {
					CPUs    int    `json:"cpus"`
					Sockets int    `json:"sockets"`
					Cores   int    `json:"cores"`
					Model   string `json:"model"`
				} `json:"cpuinfo"`
			}
			err := c.Get(ctx, "/nodes/"+url.PathEscape(n.Name)+"/status", nil, &st)
			if err != nil {
				if pve.IsForbidden(err) {
					deny(err)
					return
				}
				mu.Lock()
				warn("node %s status: %v", n.Name, err)
				mu.Unlock()
				return
			}
			mu.Lock()
			// Proxmox reports cores as the total over all sockets.
			n.Sockets, n.Cores, n.CPUModel = st.CPUInfo.Sockets, st.CPUInfo.Cores, st.CPUInfo.Model
			if st.CPUInfo.CPUs > 0 {
				n.Threads = st.CPUInfo.CPUs
			}
			mu.Unlock()
		}) {
			break
		}
		if !send(func() {
			defer prog.step()
			var nets []struct {
				Iface     string `json:"iface"`
				Type      string `json:"type"`
				VLANAware num    `json:"bridge_vlan_aware"`
			}
			q := url.Values{"type": {"any_bridge"}}
			err := c.Get(ctx, "/nodes/"+url.PathEscape(n.Name)+"/network", q, &nets)
			if err != nil {
				if pve.IsForbidden(err) {
					deny(err)
					return
				}
				mu.Lock()
				warn("node %s networks: %v", n.Name, err)
				mu.Unlock()
				return
			}
			mu.Lock()
			for _, b := range nets {
				n.Bridges = append(n.Bridges, model.Bridge{Name: b.Iface, VLANAware: b.VLANAware != 0})
			}
			sort.Slice(n.Bridges, func(i, j int) bool { return n.Bridges[i].Name < n.Bridges[j].Name })
			mu.Unlock()
		}) {
			break
		}
	}

	for _, g := range guests {
		g := g
		base := "/nodes/" + url.PathEscape(g.Node) + "/" + g.Type + "/" + strconv.Itoa(g.VMID)
		if !nodeOnline[g.Node] {
			mu.Lock()
			warn("%s %d: node %s is offline, details skipped", g.Type, g.VMID, g.Node)
			mu.Unlock()
			prog.step()
			prog.step()
			prog.step()
			continue
		}
		if !send(func() {
			defer prog.step()
			var cfg map[string]any
			if err := c.Get(ctx, base+"/config", nil, &cfg); err != nil {
				if pve.IsForbidden(err) {
					deny(err)
					return
				}
				mu.Lock()
				warn("%s %d config: %v", g.Type, g.VMID, err)
				mu.Unlock()
				return
			}
			gc := parseConfig(g.Type, cfg, storageType)
			mu.Lock()
			g.Volumes, g.Networks, g.NICs, g.OSType, g.Created = gc.Volumes, gc.Networks, gc.NICs, gc.OSType, gc.Created
			g.BootBus = gc.BootBus
			g.Windows = g.Type == "qemu" && isWindows(gc.OSType)
			if gc.Passthrough {
				g.Flags = append(g.Flags, "passthrough")
			}
			for _, nic := range gc.NICs {
				if nic.MAC != "" && own[nic.MAC] {
					addFlag(g, "self")
				}
			}
			mu.Unlock()
			if g.Type != "qemu" || g.Template {
				return
			}
			// The guest agent, read through Proxmox with read only agent commands.
			status := agentStatus(gc.AgentEnabled, g.Status == "running", major, nil)
			if status == "" {
				var info struct {
					Version string `json:"version"`
				}
				if err := agentGet(ctx, c, base, "info", &info); err != nil {
					status = agentStatus(true, true, major, err)
				} else {
					status = "installed"
				}
			}
			var osi struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				PrettyName string `json:"pretty-name"`
				Version    string `json:"version"`
			}
			var fs []struct {
				Type  string            `json:"type"`
				Used  *float64          `json:"used-bytes"`
				Total *float64          `json:"total-bytes"`
				Disk  []json.RawMessage `json:"disk"`
			}
			var ifs []struct {
				MAC   string `json:"hardware-address"`
				Addrs []struct {
					IP   string `json:"ip-address"`
					Type string `json:"ip-address-type"`
				} `json:"ip-addresses"`
			}
			var used float64
			haveFS, haveIfs := false, false
			if status == "installed" {
				if agentGet(ctx, c, base, "get-osinfo", &osi) != nil {
					osi.ID = ""
				}
				if agentGet(ctx, c, base, "get-fsinfo", &fs) == nil {
					for _, f := range fs {
						if f.Used == nil || f.Total == nil || *f.Total <= 0 || len(f.Disk) == 0 {
							continue // pseudo file systems and ones not on a disk
						}
						used += *f.Used
						haveFS = true
					}
				}
				if g.Windows || osi.ID == "mswindows" {
					haveIfs = agentGet(ctx, c, base, "network-get-interfaces", &ifs) == nil
				}
			}
			mu.Lock()
			defer mu.Unlock()
			g.Agent = status
			if status == "installed" {
				agentOK[g] = true
				name := osi.PrettyName
				if name == "" {
					name = strings.TrimSpace(osi.Name + " " + osi.Version)
				}
				g.OSName = clip(name, 80)
				if osi.ID == "mswindows" {
					g.Windows = true
				}
				if haveFS {
					guestUsed[g] = uint64(used)
				}
				if haveIfs {
					for i := range g.NICs {
						for _, it := range ifs {
							if strings.EqualFold(it.MAC, g.NICs[i].MAC) && hasAddress(it.Addrs) {
								g.NICs[i].Address = true
							}
						}
					}
				}
			}
		}) {
			break
		}
		h := hists[g]
		for _, cf := range []string{"AVERAGE", "MAX"} {
			cf := cf
			if !send(func() {
				defer prog.step()
				var pts []map[string]any
				q := url.Values{"timeframe": {"month"}, "cf": {cf}}
				if err := c.Get(ctx, base+"/rrddata", q, &pts); err != nil {
					if pve.IsForbidden(err) {
						deny(err)
						return
					}
					mu.Lock()
					warn("%s %d write history: %v", g.Type, g.VMID, err)
					mu.Unlock()
					return
				}
				vals, times, step := series(pts, "diskwrite")
				mu.Lock()
				defer mu.Unlock()
				if cf == "AVERAGE" {
					h.avg, h.avgT, h.avgStep = vals, times, step
				} else {
					h.max, h.maxT, h.maxStep = vals, times, step
				}
			}) {
				break
			}
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if denied != nil {
		return denied
	}

	// History counts only from the guest's creation: Proxmox keeps the graphs of a
	// deleted guest, and a new guest with the same ID would inherit them.
	peak := map[int64]float64{}
	for _, g := range guests {
		h := hists[g]
		keep := func(t int64, step float64) bool {
			return g.Created <= 0 || float64(t)-step >= float64(g.Created)
		}
		var sum float64
		var n int
		for i, v := range h.avg {
			if keep(h.avgT[i], h.avgStep) {
				sum += v
				n++
			}
		}
		if n > 0 {
			g.WriteAvgBps = sum / float64(n)
			g.HistoryDays = float64(n) * h.avgStep / 86400
		}
		for i, v := range h.max {
			if !keep(h.maxT[i], h.maxStep) {
				continue
			}
			if v > g.WritePeakBps {
				g.WritePeakBps = v
			}
			peak[h.maxT[i]] += v
		}
	}

	// Totals, storage fill and flags.
	for _, s := range storages {
		sort.Strings(s.Nodes)
	}
	provOn := map[string]uint64{} // storage key -> provisioned bytes of guest volumes
	keyFor := func(st, node string) string {
		if _, ok := storages[st]; ok {
			return st
		}
		return st + "@" + node
	}
	for _, g := range guests {
		g.ProvisionedBytes = 0
		for _, v := range g.Volumes {
			g.ProvisionedBytes += v.SizeBytes
			if v.Storage != "" {
				provOn[keyFor(v.Storage, g.Node)] += v.SizeBytes
			}
		}
	}
	for k, s := range storages {
		s.Provisioned = provOn[k]
	}
	thick := func(st, node string) bool {
		s := storages[keyFor(st, node)]
		return s != nil && (s.Type == "lvm" || s.Type == "iscsi" || s.Type == "iscsidirect")
	}
	fill := func(st, node string) float64 {
		s := storages[keyFor(st, node)]
		if s == nil {
			return 1
		}
		if thick(st, node) {
			return 1 // thick: the full size is allocated
		}
		if s.Provisioned == 0 || s.Used == 0 {
			return 1
		}
		f := float64(s.Used) / float64(s.Provisioned)
		if f > 1 {
			f = 1
		}
		return f
	}
	haSID := map[string]bool{}
	for _, h := range cl.HA {
		haSID[h.SID] = true
	}
	replicated := map[int]bool{}
	for _, j := range cl.Replication {
		if !j.Disabled {
			replicated[j.Guest] = true
		}
	}
	sharedSt := func(st, node string) bool {
		s := storages[keyFor(st, node)]
		return s != nil && s.Shared
	}
	for _, g := range guests {
		var est float64
		allThick := len(g.Volumes) > 0
		for _, v := range g.Volumes {
			if v.BindMount {
				continue
			}
			if g.Type == "lxc" && v.Key == "rootfs" && rootUsed[g] > 0 {
				est += float64(rootUsed[g])
				continue
			}
			if !thick(v.Storage, g.Node) {
				allThick = false
			}
			est += float64(v.SizeBytes) * fill(v.Storage, g.Node)
		}
		g.UsedSource = "estimate"
		switch {
		case g.Type == "lxc" && rootUsed[g] > 0:
			g.UsedSource = "container"
		case g.Type == "qemu" && allThick:
			g.UsedSource = "thick"
		case g.Type == "qemu" && agentOK[g] && guestUsed[g] > 0:
			est = float64(guestUsed[g])
			g.UsedSource = "guest"
		}
		g.UsedBytesEst = uint64(est)
		if g.UsedBytesEst > g.ProvisionedBytes && g.ProvisionedBytes > 0 {
			g.UsedBytesEst = g.ProvisionedBytes
		}
		g.VirtIO = virtioVerdict(g)
		// HA that cannot restart the guest on another node.
		sid := map[string]string{"qemu": "vm:", "lxc": "ct:"}[g.Type] + strconv.Itoa(g.VMID)
		if haSID[sid] {
			for _, rl := range cl.HARules {
				for _, x := range rl.Resources {
					if x == sid {
						g.HARules = append(g.HARules, rl.ID)
					}
				}
			}
			for _, h := range cl.HA {
				if h.SID == sid && h.Group != "" && len(g.HARules) == 0 {
					g.HARules = append(g.HARules, h.Group)
				}
			}
			if len(cl.Nodes) > 1 {
				for _, v := range g.Volumes {
					if v.BindMount || v.Storage == "" || sharedSt(v.Storage, g.Node) {
						continue
					}
					if v.StorageType == "zfspool" {
						if !replicated[g.VMID] {
							addFlag(g, "ha_no_repl")
						}
					} else {
						addFlag(g, "ha_local")
					}
				}
			}
		}
		flagsFor(g, false)
		// A DR site's own guests and Discover's own container start unticked.
		g.Protect = !g.Template && cl.Role != model.RoleDR
		for _, f := range g.Flags {
			if f == "self" {
				g.Protect = false
			}
		}
		cl.Guests = append(cl.Guests, *g)
	}
	sort.Slice(cl.Guests, func(i, j int) bool { return cl.Guests[i].VMID < cl.Guests[j].VMID })
	for _, s := range storages {
		cl.Storages = append(cl.Storages, *s)
	}
	sort.Slice(cl.Storages, func(i, j int) bool {
		if cl.Storages[i].Name != cl.Storages[j].Name {
			return cl.Storages[i].Name < cl.Storages[j].Name
		}
		return strings.Join(cl.Storages[i].Nodes, ",") < strings.Join(cl.Storages[j].Nodes, ",")
	})
	for t, v := range peak {
		cl.WritePeakSeries = append(cl.WritePeakSeries, model.Point{T: t, V: v})
	}
	sort.Slice(cl.WritePeakSeries, func(i, j int) bool { return cl.WritePeakSeries[i].T < cl.WritePeakSeries[j].T })
	cl.CollectedAt = time.Now().UTC()
	return nil
}

// agentStatus says what Discover knows of a VM's guest agent. With err nil and the
// agent enabled on a running VM of Proxmox VE 9 or later, it returns "" to ask for a check.
func agentStatus(enabled, running bool, major int, err error) string {
	switch {
	case !enabled:
		return "not_enabled"
	case !running:
		return "stopped"
	case major > 0 && major < 9:
		return "not_checked" // Proxmox VE 8 needs VM.Monitor, which is more than read only
	case err == nil:
		return ""
	}
	var ae *pve.APIError
	if errors.As(err, &ae) {
		switch {
		case ae.Status == 401 || ae.Status == 403:
			return "not_checked"
		case strings.Contains(ae.Msg, "No QEMU guest agent configured"):
			return "not_enabled"
		case strings.Contains(ae.Msg, "is not running") && !strings.Contains(ae.Msg, "agent"):
			return "stopped"
		}
	}
	return "not_answering"
}

// agentGet runs one read only guest agent command through Proxmox.
func agentGet(ctx context.Context, c *pve.Client, base, cmd string, out any) error {
	var wrap struct {
		Result json.RawMessage `json:"result"`
	}
	if err := c.Get(ctx, base+"/agent/"+cmd, nil, &wrap); err != nil {
		return err
	}
	if len(wrap.Result) == 0 {
		return errors.New("no result")
	}
	return json.Unmarshal(wrap.Result, out)
}

// hasAddress is true for a usable address: not loopback and not link local.
func hasAddress(addrs []struct {
	IP   string `json:"ip-address"`
	Type string `json:"ip-address-type"`
}) bool {
	for _, a := range addrs {
		ip := strings.ToLower(a.IP)
		if ip == "" || strings.HasPrefix(ip, "127.") || ip == "::1" || strings.HasPrefix(ip, "169.254.") || strings.HasPrefix(ip, "fe80:") {
			continue
		}
		return true
	}
	return false
}

// readHARules reads HA rules (Proxmox VE 9) or, before them, HA groups.
func readHARules(ctx context.Context, c *pve.Client, cl *model.Cluster) error {
	var rules []struct {
		Rule      string `json:"rule"`
		Type      string `json:"type"`
		Resources string `json:"resources"`
		Nodes     string `json:"nodes"`
		Strict    num    `json:"strict"`
		Disable   num    `json:"disable"`
	}
	err := c.Get(ctx, "/cluster/ha/rules", nil, &rules)
	if err == nil {
		for _, r := range rules {
			cl.HARules = append(cl.HARules, model.HARule{ID: r.Rule, Kind: r.Type, Resources: splitList(r.Resources),
				Nodes: splitList(r.Nodes), Strict: r.Strict != 0, Disabled: r.Disable != 0})
		}
		return nil
	}
	var ae *pve.APIError
	if !errors.As(err, &ae) || (ae.Status != 501 && ae.Status != 404) {
		return err
	}
	var groups []struct {
		Group      string `json:"group"`
		Nodes      string `json:"nodes"`
		Restricted num    `json:"restricted"`
	}
	if err := c.Get(ctx, "/cluster/ha/groups", nil, &groups); err != nil {
		return err
	}
	for _, g := range groups {
		var members []string
		for _, h := range cl.HA {
			if h.Group == g.Group {
				members = append(members, h.SID)
			}
		}
		cl.HARules = append(cl.HARules, model.HARule{ID: g.Group, Kind: "group", Resources: members, Nodes: splitList(g.Nodes), Strict: g.Restricted != 0})
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

var ipv4 = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`)
var ipv6 = regexp.MustCompile(`\[?\b[0-9a-fA-F]{1,4}(?::[0-9a-fA-F]{0,4}){2,7}\b\]?(?::\d+)?`)

// scrubAddrs keeps IP addresses out of notes that end up in the report.
func scrubAddrs(s string) string {
	return ipv6.ReplaceAllString(ipv4.ReplaceAllString(s, "[address]"), "[address]")
}

// series pulls one field out of rrddata points, skipping gaps, and returns the
// values, their timestamps and the step between points in seconds.
func series(pts []map[string]any, field string) ([]float64, []int64, float64) {
	vals := make([]float64, 0, len(pts))
	times := make([]int64, 0, len(pts))
	var prevT int64
	step := 1800.0
	for _, p := range pts {
		t := toFloat(p["time"])
		if prevT != 0 && t > 0 {
			if d := float64(int64(t) - prevT); d > 0 {
				step = d
			}
		}
		if t > 0 {
			prevT = int64(t)
		}
		v, ok := p[field]
		if !ok || v == nil {
			continue
		}
		f := toFloat(v)
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			continue
		}
		vals = append(vals, f)
		times = append(times, int64(t))
	}
	return vals, times, step
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, err := strconv.ParseFloat(x, 64)
		if err != nil {
			return math.NaN()
		}
		return f
	case int:
		return float64(x)
	}
	return math.NaN()
}

func collectCeph(ctx context.Context, c *pve.Client, cl *model.Cluster, storages map[string]*model.Storage) {
	usesCeph := false
	for _, s := range storages {
		if s.Type == "rbd" || s.Type == "cephfs" {
			usesCeph = true
		}
	}
	var st struct {
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
		OSDMap struct {
			NumOSDs   int `json:"num_osds"`
			NumUpOSDs int `json:"num_up_osds"`
			OSDMap    *struct {
				NumOSDs   int `json:"num_osds"`
				NumUpOSDs int `json:"num_up_osds"`
			} `json:"osdmap"`
		} `json:"osdmap"`
		PGMap struct {
			BytesUsed  uint64 `json:"bytes_used"`
			BytesTotal uint64 `json:"bytes_total"`
		} `json:"pgmap"`
	}
	if err := c.Get(ctx, "/cluster/ceph/status", nil, &st); err != nil {
		if usesCeph {
			cl.Warnings = append(cl.Warnings, "Ceph storage is used but its status could not be read (external Ceph or no rights)")
		}
		return
	}
	if st.Health.Status == "" {
		return
	}
	ceph := &model.Ceph{Health: st.Health.Status, OSDs: st.OSDMap.NumOSDs, OSDsUp: st.OSDMap.NumUpOSDs,
		BytesUsed: st.PGMap.BytesUsed, BytesTotal: st.PGMap.BytesTotal}
	if st.OSDMap.OSDMap != nil {
		ceph.OSDs, ceph.OSDsUp = st.OSDMap.OSDMap.NumOSDs, st.OSDMap.OSDMap.NumUpOSDs
	}
	for _, n := range cl.Nodes {
		if !n.Online {
			continue
		}
		var pools []struct {
			Name    string  `json:"pool_name"`
			Size    int     `json:"size"`
			MinSize int     `json:"min_size"`
			Used    uint64  `json:"bytes_used"`
			Pct     float64 `json:"percent_used"`
		}
		if err := c.Get(ctx, "/nodes/"+url.PathEscape(n.Name)+"/ceph/pool", nil, &pools); err != nil {
			continue
		}
		for _, p := range pools {
			ceph.Pools = append(ceph.Pools, model.CephPool{Name: p.Name, Size: p.Size, MinSize: p.MinSize, BytesUsed: p.Used, PctUsed: p.Pct * 100})
		}
		break
	}
	cl.Ceph = ceph
}
