// Package mockpve is a fake Proxmox VE API for tests and local development.
// Its answers follow the shapes the real API returns.
package mockpve

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
)

// Env is one fake cluster.
type Env struct {
	Version   string
	Cluster   string // empty for a standalone host
	Nodes     []Node
	Storages  []Storage
	Guests    []Guest
	Backups   []map[string]any
	Repl      []map[string]any
	HA        []map[string]any
	Ceph      bool
	ExtraPriv bool // give the token a right beyond Audit
	NoRights  bool // a token with no role at all: it signs in and sees nothing
	HARules   []map[string]any
	TokenID   string
	Secret    string
	Step      int // rrd step in seconds: 1800 for PVE 9, 43200 for PVE 8
}

type Node struct {
	Name    string
	Threads int
	Sockets int
	Cores   int
	Model   string
	Mem     uint64
	MemUsed uint64
	Bridges []string
	Offline bool
}

type Storage struct {
	Name    string
	Type    string
	Shared  bool
	Content string
	Total   uint64
	Used    uint64
	Nodes   []string             // nil means all
	PerNode map[string][2]uint64 // total and used of a local storage on each node
}

type Guest struct {
	VMID     int
	Type     string // qemu or lxc
	Name     string
	Node     string
	Running  bool
	Template bool
	Cores    int
	Mem      uint64
	Disks    []string // config values, such as "local-lvm:vm-100-disk-0,size=32G"
	Nets     []string // bridge or bridge.tag
	Extra    map[string]string
	WriteBps float64 // average write rate while running
	RootUsed uint64  // containers: used bytes of the root volume
	Pool     string
	HA       string
	HAGroup  string // Proxmox VE 8 HA group

	Created int64   // creation time written to the config; 0 leaves meta out
	OldBps  float64 // write rate of an earlier guest with the same ID, before Created
	Agent   string  // VMs: "" no agent, "up" answering, "down" enabled but not running
	OSType  string  // VMs: defaults to l26
	Bus     string  // VMs: scsi (VirtIO SCSI, the default), virtio, sata, ide or lsi
	NIC     string  // VMs: network card model, virtio by default
	FSUsed  uint64  // bytes used inside the guest, as its agent reports
	MAC     string  // first network card's MAC, to test finding Discover itself
}

const GiB = 1 << 30

// Server runs env over TLS. Requests counts every request; Bad counts any that
// were not GET.
type Server struct {
	*httptest.Server
	Requests atomic.Int64
	Bad      atomic.Int64
	env      Env
}

// Start serves env on a local TLS port.
func Start(env Env) *Server {
	if env.TokenID == "" {
		env.TokenID = "root@pam!discoverprod"
	}
	if env.Secret == "" {
		env.Secret = "5a1d3e2c-7b4f-4c1a-9e8d-0f6b2a3c4d5e"
	}
	if env.Step == 0 {
		env.Step = 1800
		if strings.HasPrefix(env.Version, "8.") {
			env.Step = 43200
		}
	}
	s := &Server{env: env}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	return s
}

// Endpoint is host:port of the server.
func (s *Server) Endpoint() string { return strings.TrimPrefix(s.URL, "https://") }

func (s *Server) TokenID() string { return s.env.TokenID }
func (s *Server) Secret() string  { return s.env.Secret }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.Requests.Add(1)
	if r.Method != http.MethodGet {
		s.Bad.Add(1)
		http.Error(w, `{"data":null}`, http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Authorization") != "PVEAPIToken="+s.env.TokenID+"="+s.env.Secret {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"data":null,"message":"authentication failure"}`))
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/api2/json")
	data, status := s.route(p, r)
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	if status != 0 {
		msg := http.StatusText(status)
		if m, ok := data.(string); ok && m != "" {
			msg = m // Proxmox puts its reason in the message
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": msg})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (s *Server) route(p string, r *http.Request) (any, int) {
	e := &s.env
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/version":
		return map[string]any{"version": e.Version, "release": e.Version[:3], "repoid": "abcdef12"}, 0
	case p == "/access/permissions":
		if e.NoRights {
			return map[string]any{}, 0
		}
		privs := map[string]int{"Sys.Audit": 1, "VM.Audit": 1, "Datastore.Audit": 1, "Pool.Audit": 1, "SDN.Audit": 1, "Mapping.Audit": 1}
		if !strings.HasPrefix(e.Version, "8.") {
			privs["VM.GuestAgent.Audit"] = 1
		}
		if e.ExtraPriv {
			privs["VM.PowerMgmt"] = 1
		}
		return map[string]any{"/": privs}, 0
	case e.NoRights && p != "/version" && p != "/cluster/resources" && p != "/storage" && !strings.HasPrefix(p, "/nodes"):
		return "Permission check failed (/, Sys.Audit)", http.StatusForbidden
	case p == "/cluster/status":
		var out []map[string]any
		if e.Cluster != "" {
			out = append(out, map[string]any{"type": "cluster", "id": "cluster", "name": e.Cluster, "quorate": 1, "nodes": len(e.Nodes), "version": 7})
		}
		for i, n := range e.Nodes {
			out = append(out, map[string]any{"type": "node", "id": "node/" + n.Name, "name": n.Name, "online": b2i(!n.Offline), "nodeid": i + 1, "ip": fmt.Sprintf("10.0.0.%d", i+1), "local": b2i(i == 0), "level": ""})
		}
		return out, 0
	case p == "/cluster/resources":
		return s.resources(), 0
	case p == "/storage":
		var out []map[string]any
		for _, st := range e.Storages {
			d := map[string]any{"storage": st.Name, "type": st.Type, "content": st.Content, "digest": "x"}
			if st.Shared {
				d["shared"] = 1
			}
			out = append(out, d)
		}
		return out, 0
	case p == "/cluster/backup":
		return orEmpty(e.Backups), 0
	case p == "/cluster/replication":
		return orEmpty(e.Repl), 0
	case p == "/cluster/ha/resources":
		return orEmpty(e.HA), 0
	case p == "/cluster/ha/rules":
		if strings.HasPrefix(e.Version, "8.") {
			return nil, http.StatusNotImplemented
		}
		return orEmpty(e.HARules), 0
	case p == "/cluster/ha/groups":
		var out []map[string]any
		seen := map[string]bool{}
		for _, g := range e.Guests {
			if g.HAGroup != "" && !seen[g.HAGroup] {
				seen[g.HAGroup] = true
				out = append(out, map[string]any{"group": g.HAGroup, "nodes": g.Node + ":2", "restricted": 0, "type": "group"})
			}
		}
		return orEmpty(out), 0
	case p == "/cluster/ceph/status":
		if !e.Ceph {
			return nil, http.StatusInternalServerError // what a node without Ceph answers
		}
		return map[string]any{
			"health": map[string]any{"status": "HEALTH_OK"},
			"osdmap": map[string]any{"num_osds": 12, "num_up_osds": 12, "num_in_osds": 12},
			"pgmap":  map[string]any{"bytes_used": 18.4e12, "bytes_total": 46.1e12, "bytes_avail": 27.7e12},
		}, 0
	case len(parts) >= 2 && parts[0] == "nodes":
		node := s.node(parts[1])
		if node == nil {
			return nil, http.StatusNotFound
		}
		if node.Offline {
			return nil, 595 // what pveproxy answers for a node it cannot reach
		}
		switch {
		case len(parts) == 3 && parts[2] == "status":
			return map[string]any{"cpuinfo": map[string]any{"cpus": node.Threads, "sockets": node.Sockets, "cores": node.Cores, "model": node.Model, "mhz": "2900.000"},
				"memory": map[string]any{"total": node.Mem, "used": node.MemUsed}, "pveversion": "pve-manager/" + e.Version}, 0
		case len(parts) == 3 && parts[2] == "network":
			var out []map[string]any
			for _, b := range node.Bridges {
				out = append(out, map[string]any{"iface": b, "type": "bridge", "active": 1, "bridge_vlan_aware": 1, "bridge_ports": "eno1"})
			}
			return out, 0
		case len(parts) == 4 && parts[2] == "ceph" && parts[3] == "pool":
			if !e.Ceph {
				return nil, http.StatusInternalServerError
			}
			return []map[string]any{
				{"pool_name": "ceph-vm", "size": 3, "min_size": 2, "bytes_used": 5.9e12, "percent_used": 0.39},
				{"pool_name": ".mgr", "size": 3, "min_size": 2, "bytes_used": 1.2e8, "percent_used": 0.0},
			}, 0
		case len(parts) == 5 && (parts[2] == "qemu" || parts[2] == "lxc"):
			id, _ := strconv.Atoi(parts[3])
			g := s.guest(parts[2], id)
			if g == nil || g.Node != node.Name {
				return nil, http.StatusInternalServerError
			}
			switch parts[4] {
			case "config":
				return s.config(g), 0
			case "rrddata":
				return s.rrd(g, r.URL.Query().Get("cf")), 0
			}
		case len(parts) == 6 && parts[2] == "qemu" && parts[4] == "agent":
			id, _ := strconv.Atoi(parts[3])
			g := s.guest("qemu", id)
			if g == nil || g.Node != node.Name {
				return nil, http.StatusInternalServerError
			}
			return s.agent(g, parts[5])
		}
	}
	return nil, http.StatusNotImplemented
}

func orEmpty(x []map[string]any) any {
	if x == nil {
		return []any{}
	}
	return x
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Server) node(n string) *Node {
	for i := range s.env.Nodes {
		if s.env.Nodes[i].Name == n {
			return &s.env.Nodes[i]
		}
	}
	return nil
}

func (s *Server) guest(kind string, id int) *Guest {
	for i := range s.env.Guests {
		if s.env.Guests[i].Type == kind && s.env.Guests[i].VMID == id {
			return &s.env.Guests[i]
		}
	}
	return nil
}

func (s *Server) resources() []map[string]any {
	e := &s.env
	var out []map[string]any
	for _, n := range e.Nodes {
		st := "online"
		if n.Offline {
			st = "offline"
		}
		out = append(out, map[string]any{"id": "node/" + n.Name, "type": "node", "node": n.Name, "status": st, "maxcpu": n.Threads, "maxmem": n.Mem, "mem": n.MemUsed, "level": "", "uptime": 864000})
	}
	for _, st := range e.Storages {
		nodes := st.Nodes
		if nodes == nil {
			for _, n := range e.Nodes {
				nodes = append(nodes, n.Name)
			}
		}
		for _, n := range nodes {
			total, used := st.Total, st.Used
			if v, ok := st.PerNode[n]; ok {
				total, used = v[0], v[1]
			}
			out = append(out, map[string]any{"id": "storage/" + n + "/" + st.Name, "type": "storage", "storage": st.Name, "node": n, "status": "available",
				"plugintype": st.Type, "content": st.Content, "shared": b2i(st.Shared), "maxdisk": total, "disk": used})
		}
	}
	for _, g := range e.Guests {
		status := "stopped"
		if g.Running {
			status = "running"
		}
		var maxdisk uint64
		if len(g.Disks) > 0 {
			maxdisk = sizeOf(g.Disks[0])
		}
		d := map[string]any{"id": g.Type + "/" + strconv.Itoa(g.VMID), "type": g.Type, "vmid": g.VMID, "name": g.Name, "node": g.Node, "status": status,
			"maxcpu": g.Cores, "maxmem": g.Mem, "maxdisk": maxdisk, "template": b2i(g.Template), "diskwrite": 123456789, "netout": 1, "netin": 1}
		if g.Running {
			d["mem"] = g.Mem / 2
			d["cpu"] = 0.07
		}
		if g.Type == "lxc" {
			d["disk"] = g.RootUsed
		} else {
			d["disk"] = 0
		}
		if g.Pool != "" {
			d["pool"] = g.Pool
		}
		if g.HA != "" {
			d["hastate"] = g.HA
		}
		out = append(out, d)
	}
	return out
}

func sizeOf(disk string) uint64 {
	for _, opt := range strings.Split(disk, ",") {
		if v, ok := strings.CutPrefix(opt, "size="); ok {
			n, _ := strconv.ParseFloat(strings.TrimRight(v, "GMTK"), 64)
			switch v[len(v)-1] {
			case 'T':
				return uint64(n * (1 << 40))
			case 'G':
				return uint64(n * (1 << 30))
			case 'M':
				return uint64(n * (1 << 20))
			}
		}
	}
	return 0
}

func (s *Server) config(g *Guest) map[string]any {
	c := map[string]any{"name": g.Name, "cores": g.Cores, "memory": strconv.FormatUint(g.Mem/(1<<20), 10), "digest": "abc"}
	if g.Template {
		c["template"] = 1
	}
	if g.Created > 0 {
		c["meta"] = fmt.Sprintf("creation-qemu=9.2.0,ctime=%d", g.Created)
	}
	if g.Type == "qemu" {
		c["ostype"] = "l26"
		if g.OSType != "" {
			c["ostype"] = g.OSType
		}
		if g.Agent != "" {
			c["agent"] = "1"
		}
		bus, hw := "scsi", "virtio-scsi-single"
		switch g.Bus {
		case "virtio", "sata", "ide":
			bus, hw = g.Bus, ""
		case "lsi":
			hw = "lsi"
		}
		if hw != "" {
			c["scsihw"] = hw
		}
		c["boot"] = "order=" + bus + "0;net0"
		c["ide2"] = "none,media=cdrom"
		if bus == "ide" {
			c["ide3"] = "none,media=cdrom"
			delete(c, "ide2")
		}
		for i, d := range g.Disks {
			c[fmt.Sprintf("%s%d", bus, i)] = d
		}
		model := g.NIC
		if model == "" {
			model = "virtio"
		}
		for i, n := range g.Nets {
			br, tag, _ := strings.Cut(n, ".")
			v := fmt.Sprintf("%s=%s,bridge=%s,firewall=1", model, s.mac(g, i), br)
			if tag != "" {
				v += ",tag=" + tag
			}
			c[fmt.Sprintf("net%d", i)] = v
		}
	} else {
		c["ostype"] = "debian"
		c["hostname"] = g.Name
		c["memory"] = int(g.Mem / (1 << 20)) // containers return a number
		for i, d := range g.Disks {
			if i == 0 {
				c["rootfs"] = d
			} else {
				c[fmt.Sprintf("mp%d", i-1)] = d
			}
		}
		for i, n := range g.Nets {
			br, tag, _ := strings.Cut(n, ".")
			v := fmt.Sprintf("name=eth%d,bridge=%s,hwaddr=%s,ip=dhcp,type=veth", i, br, s.mac(g, i))
			if tag != "" {
				v += ",tag=" + tag
			}
			c[fmt.Sprintf("net%d", i)] = v
		}
	}
	for k, v := range g.Extra {
		c[k] = v
	}
	return c
}

// rrd returns 30 days of points in the server's step, with a daily rhythm and
// gaps while the guest was stopped.
func (s *Server) rrd(g *Guest, cf string) []map[string]any {
	step := s.env.Step
	n := 30 * 86400 / step
	end := int64(1766188800) // 20 Dec 2025 00:00 UTC, aligned to every step used here
	rng := rand.New(rand.NewSource(int64(g.VMID)))
	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		t := end - int64((n-1-i)*step)
		p := map[string]any{"time": t, "maxcpu": g.Cores, "maxmem": g.Mem}
		if g.Created > 0 && t < g.Created {
			if g.OldBps > 0 { // the graphs of a deleted guest that had this ID
				v := g.OldBps
				if cf == "MAX" {
					v *= 2
				}
				p["diskwrite"] = v
			}
			out = append(out, p)
			continue
		}
		if g.Running && !g.Template {
			hour := float64((t % 86400) / 3600)
			rhythm := 0.55 + 0.9*math.Exp(-math.Pow(hour-2, 2)/6) + 0.25*math.Sin(hour/24*2*math.Pi)
			v := g.WriteBps * rhythm * (0.8 + 0.4*rng.Float64())
			if cf == "MAX" {
				v *= 2.2 + rng.Float64()
			}
			p["diskwrite"] = v
			p["diskread"] = v * 1.7
			p["cpu"] = 0.05
		}
		out = append(out, p)
	}
	return out
}

// MAC is the address of a guest's network card i.
func (s *Server) mac(g *Guest, i int) string {
	if i == 0 && g.MAC != "" {
		return g.MAC
	}
	kind := 0
	if g.Type == "lxc" {
		kind = 1
	}
	return fmt.Sprintf("BC:24:11:%02X:%02X:%02X", kind, g.VMID%256, i)
}

// agent answers the read only guest agent commands the way Proxmox VE 9 does.
func (s *Server) agent(g *Guest, cmd string) (any, int) {
	if strings.HasPrefix(s.env.Version, "8.") {
		return fmt.Sprintf("Permission check failed (/vms/%d, VM.Monitor)", g.VMID), http.StatusForbidden
	}
	switch {
	case g.Agent == "":
		return "No QEMU guest agent configured", http.StatusInternalServerError
	case !g.Running:
		return fmt.Sprintf("VM %d is not running", g.VMID), http.StatusInternalServerError
	case g.Agent == "down":
		return "QEMU guest agent is not running", http.StatusInternalServerError
	}
	win := strings.HasPrefix(g.OSType, "w")
	switch cmd {
	case "info":
		return map[string]any{"result": map[string]any{"version": "9.2.0", "supported_commands": []any{}}}, 0
	case "get-osinfo":
		if win {
			return map[string]any{"result": map[string]any{"id": "mswindows", "name": "Microsoft Windows", "pretty-name": "Windows Server 2022 Standard", "version": "Microsoft Windows Server 2022", "kernel-release": "20348"}}, 0
		}
		return map[string]any{"result": map[string]any{"id": "debian", "name": "Debian GNU/Linux", "pretty-name": "Debian GNU/Linux 13 (trixie)", "version": "13 (trixie)", "kernel-release": "6.12.0"}}, 0
	case "get-fsinfo":
		used := g.FSUsed
		total := sizeOf(g.Disks[0])
		return map[string]any{"result": []any{
			map[string]any{"name": "sda1", "mountpoint": "/", "type": "ext4", "used-bytes": used, "total-bytes": total, "disk": []any{map[string]any{"bus-type": "scsi"}}},
			map[string]any{"name": "tmpfs", "mountpoint": "/run", "type": "tmpfs", "used-bytes": 1 << 20, "total-bytes": 1 << 28, "disk": []any{}},
		}}, 0
	case "network-get-interfaces":
		var out []any
		for i := range g.Nets {
			out = append(out, map[string]any{"name": fmt.Sprintf("Ethernet %d", i), "hardware-address": strings.ToLower(s.mac(g, i)),
				"ip-addresses": []any{map[string]any{"ip-address": fmt.Sprintf("10.10.%d.%d", i, g.VMID%250), "ip-address-type": "ipv4", "prefix": 24}}})
		}
		return map[string]any{"result": out}, 0
	}
	return nil, http.StatusNotImplemented
}
