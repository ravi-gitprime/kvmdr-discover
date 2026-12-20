// Package collect reads one Proxmox VE cluster through the read only API client
// and turns it into the model the report is built from.
package collect

import (
	"context"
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
	Workers int // parallel API calls, default 8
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
func Collect(ctx context.Context, c *pve.Client, cl *model.Cluster, opt Options, prog *Progress) error {
	if opt.Workers <= 0 {
		opt.Workers = 8
	}
	warn := func(format string, a ...any) {
		if len(cl.Warnings) < 200 {
			cl.Warnings = append(cl.Warnings, scrubAddrs(fmt.Sprintf(format, a...)))
		}
	}
	prog.set("overview", 0, 6)

	var ver struct {
		Version string `json:"version"`
		Release string `json:"release"`
	}
	if err := c.Get(ctx, "/version", nil, &ver); err != nil {
		if pve.IsForbidden(err) {
			return fmt.Errorf("the token was refused; check the token id, secret and that it has the PVEAuditor role on /")
		}
		return err
	}
	cl.Version = ver.Version
	prog.step()

	// Which rights does the token have? Anything beyond Audit is worth a warning.
	var perms map[string]map[string]num
	if err := c.Get(ctx, "/access/permissions", nil, &perms); err == nil {
		set := map[string]bool{}
		for _, privs := range perms {
			for p := range privs { // a listed privilege is granted; the value is only the propagate flag
				set[p] = true
			}
		}
		for p := range set {
			cl.TokenPrivileges = append(cl.TokenPrivileges, p)
		}
		sort.Strings(cl.TokenPrivileges)
	}
	prog.step()

	var cstatus []struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Quorate num    `json:"quorate"`
		Online  num    `json:"online"`
	}
	if err := c.Get(ctx, "/cluster/status", nil, &cstatus); err != nil {
		warn("cluster status: %v", err)
	}
	online := map[string]bool{}
	for _, s := range cstatus {
		switch s.Type {
		case "cluster":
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
	_ = c.Get(ctx, "/storage", nil, &stdefs)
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
			if r.Type == "lxc" {
				g.UsedBytesEst = uint64(r.Disk) // used space of the root volume, refined below
			}
			guests = append(guests, g)
		}
	}
	sort.Slice(cl.Nodes, func(i, j int) bool { return cl.Nodes[i].Name < cl.Nodes[j].Name })
	if cl.Name == "" && len(cl.Nodes) == 1 {
		cl.Name = cl.Nodes[0].Name // standalone host
	}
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

	// Jobs and HA.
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
	if err := c.Get(ctx, "/cluster/backup", nil, &backups); err != nil && !pve.IsForbidden(err) {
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
	if err := c.Get(ctx, "/cluster/replication", nil, &repl); err != nil && !pve.IsForbidden(err) {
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
	if err := c.Get(ctx, "/cluster/ha/resources", nil, &ha); err != nil && !pve.IsForbidden(err) {
		warn("HA resources: %v", err)
	}
	for _, h := range ha {
		cl.HA = append(cl.HA, model.HAResource{SID: h.SID, State: h.State, Group: h.Group})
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
	peak := map[int64]float64{}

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
			if err := c.Get(ctx, "/nodes/"+url.PathEscape(n.Name)+"/status", nil, &st); err == nil {
				mu.Lock()
				// Proxmox reports cores as the total over all sockets.
				n.Sockets, n.Cores, n.CPUModel = st.CPUInfo.Sockets, st.CPUInfo.Cores, st.CPUInfo.Model
				if st.CPUInfo.CPUs > 0 {
					n.Threads = st.CPUInfo.CPUs
				}
				mu.Unlock()
			}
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
			if err := c.Get(ctx, "/nodes/"+url.PathEscape(n.Name)+"/network", q, &nets); err == nil {
				mu.Lock()
				for _, b := range nets {
					n.Bridges = append(n.Bridges, model.Bridge{Name: b.Iface, VLANAware: b.VLANAware != 0})
				}
				sort.Slice(n.Bridges, func(i, j int) bool { return n.Bridges[i].Name < n.Bridges[j].Name })
				mu.Unlock()
			}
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
				mu.Lock()
				warn("%s %d config: %v", g.Type, g.VMID, err)
				mu.Unlock()
				return
			}
			gc := parseConfig(g.Type, cfg, storageType)
			mu.Lock()
			g.Volumes, g.Networks, g.OSType = gc.Volumes, gc.Networks, gc.OSType
			if gc.Passthrough {
				g.Flags = append(g.Flags, "passthrough")
			}
			mu.Unlock()
		}) {
			break
		}
		for _, cf := range []string{"AVERAGE", "MAX"} {
			cf := cf
			if !send(func() {
				defer prog.step()
				var pts []map[string]any
				q := url.Values{"timeframe": {"month"}, "cf": {cf}}
				if err := c.Get(ctx, base+"/rrddata", q, &pts); err != nil {
					mu.Lock()
					warn("%s %d write history: %v", g.Type, g.VMID, err)
					mu.Unlock()
					return
				}
				vals, times, step := series(pts, "diskwrite")
				mu.Lock()
				defer mu.Unlock()
				if cf == "AVERAGE" {
					var sum float64
					for _, v := range vals {
						sum += v
					}
					if len(vals) > 0 {
						g.WriteAvgBps = sum / float64(len(vals))
						g.HistoryDays = float64(len(vals)) * step / 86400
					}
				} else {
					for i, v := range vals {
						if v > g.WritePeakBps {
							g.WritePeakBps = v
						}
						peak[times[i]] += v
					}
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
	fill := func(st, node string) float64 {
		s := storages[keyFor(st, node)]
		if s == nil {
			return 1
		}
		switch s.Type {
		case "lvm", "iscsi", "iscsidirect":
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
	for _, g := range guests {
		var est float64
		for _, v := range g.Volumes {
			if v.BindMount {
				continue
			}
			if g.Type == "lxc" && v.Key == "rootfs" && g.UsedBytesEst > 0 {
				est += float64(g.UsedBytesEst)
				continue
			}
			est += float64(v.SizeBytes) * fill(v.Storage, g.Node)
		}
		g.UsedBytesEst = uint64(est)
		if g.UsedBytesEst > g.ProvisionedBytes && g.ProvisionedBytes > 0 {
			g.UsedBytesEst = g.ProvisionedBytes
		}
		flagsFor(g, false)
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
