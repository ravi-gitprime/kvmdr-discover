package sizing

import (
	"math"
	"sort"
	"strings"

	"github.com/ravi-gitprime/kvmdr-discover/internal/collect"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

// Status of one DR fit check.
const (
	OK      = "ok"
	Warn    = "warn"
	Fail    = "fail"
	Unknown = "unknown"
)

// Check is one line of the DR fit table. Need and Have are in the check's unit.
type Check struct {
	Key     string   `json:"key"` // ram, placement, cpu, storage_type, storage, repository, networks
	Status  string   `json:"status"`
	Need    float64  `json:"need"`
	Have    float64  `json:"have"`
	Missing []string `json:"missing"` // networks with no match, guests that did not fit
}

// FitNode is a DR node with its spare capacity.
type FitNode struct {
	Cluster  string  `json:"cluster"`
	Name     string  `json:"name"`
	MemTotal float64 `json:"mem_total"`
	MemFree  float64 `json:"mem_free"`
	Threads  int     `json:"threads"`
	Placed   int     `json:"placed"`
}

// Requirements is what a DR site needs when there is none yet.
type Requirements struct {
	MemBytes    float64  `json:"mem_bytes"`
	Cores4to1   int      `json:"cores_4_to_1"`
	Cores2to1   int      `json:"cores_2_to_1"`
	TargetBytes float64  `json:"target_bytes"`
	RepoBytes   float64  `json:"repo_bytes"`
	Networks    []string `json:"networks"`
}

// Fit is the answer to "can the DR site run the protected guests?".
type Fit struct {
	Mode   string        `json:"mode"` // cluster, nodes, none; back for the DR site's guests at production
	Nodes  []FitNode     `json:"nodes"`
	Checks []Check       `json:"checks"`
	Req    *Requirements `json:"requirements,omitempty"`
}

// Overall is the worst status across the checks.
func (f Fit) Overall() string {
	if f.Mode == "none" {
		return Unknown
	}
	worst := OK
	rank := map[string]int{OK: 0, Unknown: 1, Warn: 2, Fail: 3}
	for _, c := range f.Checks {
		if rank[c.Status] > rank[worst] {
			worst = c.Status
		}
	}
	return worst
}

// DRFit runs the checks for production guests at the report's DR target.
func DRFit(r *model.Report, st Storage, _ Workload) Fit {
	return drFit(r, ProtectedOn(r, model.RoleProduction), st)
}

type nodeRef struct {
	c *model.Cluster
	n *model.Node
}

// drFit checks the DR target chosen on the Report page for the production guests.
func drFit(r *model.Report, prot []GuestRef, st Storage) Fit {
	mode := r.DRTarget.Mode
	var drNodes []nodeRef
	switch mode {
	case "cluster":
		for ci := range r.Clusters {
			c := &r.Clusters[ci]
			if c.Role != model.RoleDR {
				continue
			}
			for ni := range c.Nodes {
				if c.Nodes[ni].Online {
					drNodes = append(drNodes, nodeRef{c, &c.Nodes[ni]})
				}
			}
		}
	case "nodes":
		want := map[string]bool{}
		for _, n := range r.DRTarget.Nodes {
			want[n] = true
		}
		for ci := range r.Clusters {
			c := &r.Clusters[ci]
			for ni := range c.Nodes {
				if want[c.ID+":"+c.Nodes[ni].Name] && c.Nodes[ni].Online {
					drNodes = append(drNodes, nodeRef{c, &c.Nodes[ni]})
				}
			}
		}
	}
	repo := -1.0
	if r.Answers.RepoFreeTB > 0 {
		repo = r.Answers.RepoFreeTB * 1e12
	}
	return fitOn(mode, prot, drNodes, st, repo)
}

// backFit checks the production site for the DR site's own guests, when replication
// runs both ways. The repository there was not asked about.
func backFit(r *model.Report, back []GuestRef, st Storage) Fit {
	var nodes []nodeRef
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		if c.Role != model.RoleProduction {
			continue
		}
		for ni := range c.Nodes {
			if c.Nodes[ni].Online {
				nodes = append(nodes, nodeRef{c, &c.Nodes[ni]})
			}
		}
	}
	return fitOn("back", back, nodes, st, -1)
}

// fitOn checks whether nodes can run the guests prot. repoFree is in bytes, or
// below zero when not known.
func fitOn(mode string, prot []GuestRef, drNodes []nodeRef, st Storage, repoFree float64) Fit {
	f := Fit{Mode: mode}
	isDRNode := map[string]bool{}
	for _, d := range drNodes {
		isDRNode[d.c.ID+":"+d.n.Name] = true
	}

	// The guests that would be recovered on the DR site.
	var need []*model.Guest
	var needMem float64
	var needCPU int
	nets := map[string]bool{}
	for _, p := range prot {
		if isDRNode[p.Cluster.ID+":"+p.Guest.Node] {
			continue // already on a DR node; it would not be recovered onto itself
		}
		need = append(need, p.Guest)
		needMem += float64(p.Guest.MemBytes)
		needCPU += p.Guest.VCPUs
		for _, n := range p.Guest.Networks {
			nets[bridgeOf(n)] = true
		}
	}
	netList := keys(nets)

	if len(drNodes) == 0 {
		f.Mode = "none"
		f.Req = &Requirements{
			MemBytes:    needMem * 1.1,
			Cores4to1:   int(math.Ceil(float64(needCPU) / 4)),
			Cores2to1:   int(math.Ceil(float64(needCPU) / 2)),
			TargetBytes: st.Target,
			RepoBytes:   st.Share,
			Networks:    netList,
		}
		return f
	}

	// RAM in total.
	var free, threads float64
	var siteVCPU int
	for _, d := range drNodes {
		fn := FitNode{Cluster: d.c.Label, Name: d.n.Name, MemTotal: float64(d.n.MemTotal),
			MemFree: math.Max(0, float64(d.n.MemTotal)-float64(d.n.MemUsed)), Threads: d.n.Threads}
		f.Nodes = append(f.Nodes, fn)
		free += fn.MemFree
		threads += float64(fn.Threads)
		for _, g := range d.c.Guests {
			if g.Node == d.n.Name && g.Status == "running" && !g.Template {
				siteVCPU += g.VCPUs
			}
		}
	}
	f.Checks = append(f.Checks, Check{Key: "ram", Need: needMem, Have: free, Status: ratioStatus(needMem, free)})

	// Placement: largest first onto the node with the most free memory left.
	sort.SliceStable(need, func(i, j int) bool { return need[i].MemBytes > need[j].MemBytes })
	left := make([]float64, len(f.Nodes))
	for i := range f.Nodes {
		left[i] = f.Nodes[i].MemFree
	}
	var unplaced []string
	for _, g := range need {
		best := -1
		for i := range left {
			if left[i] >= float64(g.MemBytes) && (best < 0 || left[i] > left[best]) {
				best = i
			}
		}
		if best < 0 {
			unplaced = append(unplaced, guestLabel(g))
			continue
		}
		left[best] -= float64(g.MemBytes)
		f.Nodes[best].Placed++
	}
	pl := Check{Key: "placement", Need: float64(len(need)), Have: float64(len(need) - len(unplaced)), Status: OK}
	if len(unplaced) > 0 {
		pl.Status = Fail
		pl.Missing = unplaced
		if len(pl.Missing) > 20 {
			pl.Missing = append(pl.Missing[:20], "…")
		}
	}
	f.Checks = append(f.Checks, pl)

	// CPU: vCPUs per thread with the DR site's own running guests counted.
	ratio := 0.0
	if threads > 0 {
		ratio = float64(needCPU+siteVCPU) / threads
	}
	cpu := Check{Key: "cpu", Need: float64(needCPU + siteVCPU), Have: threads, Status: OK}
	switch {
	case threads == 0:
		cpu.Status = Unknown
	case ratio > 6:
		cpu.Status = Fail
	case ratio > 4:
		cpu.Status = Warn
	}
	f.Checks = append(f.Checks, cpu)

	// Storage at the DR site that recovered guests can run from.
	var targetFree float64
	seen := map[string]bool{}
	hasType := false
	for _, d := range drNodes {
		for _, s := range d.c.Storages {
			if !collect.DRTargetTypes[s.Type] || !contains(s.Nodes, d.n.Name) {
				continue
			}
			hasType = true
			key := d.c.ID + "/" + s.Name
			if !s.Shared {
				key += "@" + d.n.Name
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			if s.Total > s.Used {
				targetFree += float64(s.Total - s.Used)
			}
		}
	}
	stype := Check{Key: "storage_type", Status: OK}
	if !hasType {
		stype.Status = Fail
	}
	f.Checks = append(f.Checks, stype)
	f.Checks = append(f.Checks, Check{Key: "storage", Need: st.Target, Have: targetFree, Status: ratioStatus(st.Target, targetFree)})

	// Repository: only known if the customer told us its free space.
	repo := Check{Key: "repository", Need: st.Share, Status: Unknown}
	if repoFree >= 0 {
		repo.Have = repoFree
		repo.Status = ratioStatus(st.Share, repo.Have)
	}
	f.Checks = append(f.Checks, repo)

	// Networks used by protected guests that the DR site has no bridge for. With no
	// bridges read at the DR site, nothing can be said either way.
	have := map[string]bool{}
	for _, d := range drNodes {
		for _, b := range d.n.Bridges {
			have[b.Name] = true
		}
	}
	nc := Check{Key: "networks", Need: float64(len(netList)), Status: OK}
	switch {
	case len(have) == 0 && len(netList) > 0:
		nc.Status = Unknown
	default:
		for _, n := range netList {
			if !have[n] {
				nc.Missing = append(nc.Missing, n)
			}
		}
		nc.Have = float64(len(netList) - len(nc.Missing))
		if len(nc.Missing) > 0 {
			nc.Status = Warn // KVMDR maps networks at failover, so this needs a mapping, not new hardware
		}
	}
	f.Checks = append(f.Checks, nc)
	return f
}

// ratioStatus: fine with 10% headroom, tight without it, short when need exceeds have.
func ratioStatus(need, have float64) string {
	switch {
	case need <= 0:
		return OK
	case have <= 0:
		return Fail
	case need <= have*0.9:
		return OK
	case need <= have:
		return Warn
	}
	return Fail
}

func bridgeOf(n string) string {
	if b, _, ok := strings.Cut(n, "."); ok {
		return b
	}
	return n
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func guestLabel(g *model.Guest) string {
	if g.Name != "" {
		return g.Name
	}
	return g.ID
}
