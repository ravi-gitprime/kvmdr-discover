package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
)

// clone deep copies a report so anonymising never touches the live data.
func clone(r *model.Report) (*model.Report, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var out model.Report
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Anonymise replaces guest, node, cluster, pool and HA group names, and drops tags.
// Storage and network names stay: they say how the platform is built, not who runs it.
func Anonymise(r *model.Report) { anonymise(r, "en") }

func anonymise(r *model.Report, lang string) {
	r.Anonymised = true
	nodeName := map[string]string{} // clusterID:node -> new
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		label := i18n.F(lang, "anon.cluster", letters(ci))
		for wi, w := range c.Warnings {
			c.Warnings[wi] = strings.ReplaceAll(w, c.Label, label)
		}
		c.Label = label
		names := make([]string, 0, len(c.Nodes))
		for _, n := range c.Nodes {
			names = append(names, n.Name)
		}
		sort.Strings(names)
		local := map[string]string{}
		for i, n := range names {
			local[n] = fmt.Sprintf("%s%d", letters(ci), i+1)
			nodeName[c.ID+":"+n] = c.ID + ":" + local[n] // the DR target keeps the cluster ID it matches on
		}
		mapNode := func(n string) string {
			if v, ok := local[n]; ok {
				return v
			}
			return n
		}
		for ni := range c.Nodes {
			c.Nodes[ni].Name = mapNode(c.Nodes[ni].Name)
		}
		for si := range c.Storages {
			for k, n := range c.Storages[si].Nodes {
				c.Storages[si].Nodes[k] = mapNode(n)
			}
		}
		pools := map[string]string{}
		poolName := func(p string) string {
			if p == "" {
				return ""
			}
			if v, ok := pools[p]; ok {
				return v
			}
			pools[p] = fmt.Sprintf("#%d", len(pools)+1)
			return pools[p]
		}
		orig := make([]string, len(c.Guests))
		for gi := range c.Guests {
			g := &c.Guests[gi]
			orig[gi] = g.Name
			g.Node = mapNode(g.Node)
			if g.Type == "lxc" {
				g.Name = "CT " + strconv.Itoa(g.VMID)
			} else {
				g.Name = "VM " + strconv.Itoa(g.VMID)
			}
			g.Pool = poolName(g.Pool)
			g.Tags = ""
		}
		for bi := range c.BackupJobs {
			if p, ok := strings.CutPrefix(c.BackupJobs[bi].Selection, "pool "); ok {
				c.BackupJobs[bi].Selection = "pool " + poolName(p)
			}
		}
		for ri := range c.Replication {
			c.Replication[ri].Target = mapNode(c.Replication[ri].Target)
		}
		// notes can name nodes and guests; replace the longest names first so pve1 does not hit pve10
		swap := map[string]string{c.Name: label}
		for orig, repl := range local {
			swap[orig] = repl
		}
		for gi := range orig {
			if orig[gi] != "" {
				swap[orig[gi]] = c.Guests[gi].Name
			}
		}
		keys := make([]string, 0, len(swap))
		for k := range swap {
			if len(k) >= 3 {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
		for wi, w := range c.Warnings {
			for _, k := range keys {
				w = strings.ReplaceAll(w, k, swap[k])
			}
			c.Warnings[wi] = w
		}
		c.Name = label
		groups := map[string]string{}
		for hi := range c.HA {
			g := c.HA[hi].Group
			if g == "" {
				continue
			}
			if _, ok := groups[g]; !ok {
				groups[g] = fmt.Sprintf("#%d", len(groups)+1)
			}
			c.HA[hi].Group = groups[g]
		}
	}
	for i, n := range r.DRTarget.Nodes {
		if v, ok := nodeName[n]; ok {
			r.DRTarget.Nodes[i] = v
		}
	}
}

func letters(i int) string {
	s := ""
	for i >= 0 {
		s = string(rune('A'+i%26)) + s
		i = i/26 - 1
	}
	return s
}

// Attachment names inside the PDF.
const (
	DataFile   = "discover-data.json"
	GuestsFile = "discover-guests.csv"
)

// dataJSON is the report plus the worked sizing, as attached to the PDF.
func dataJSON(r *model.Report, w sizing.Workload, st sizing.Storage, fit sizing.Fit) ([]byte, error) {
	out := struct {
		*model.Report
		Sizing struct {
			Workload sizing.Workload `json:"workload"`
			Storage  sizing.Storage  `json:"storage"`
			Fit      sizing.Fit      `json:"dr_fit"`
		} `json:"sizing"`
	}{Report: r}
	out.Sizing.Workload, out.Sizing.Storage, out.Sizing.Fit = w, st, fit
	return json.MarshalIndent(out, "", "  ")
}

// guestsCSV lists every guest of every cluster.
func guestsCSV(r *model.Report) ([]byte, error) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"cluster", "role", "vmid", "type", "name", "node", "status", "template", "protect", "tier", "group",
		"vcpus", "memory_gib", "provisioned_gb", "used_gb_est", "daily_change_gb", "write_avg_mbps", "write_peak_mbps",
		"history_days", "storages", "networks", "flags"})
	for _, c := range r.Clusters {
		for _, g := range c.Guests {
			stores := map[string]bool{}
			for _, v := range g.Volumes {
				if v.Storage != "" {
					stores[v.Storage] = true
				}
			}
			var sl []string
			for s := range stores {
				sl = append(sl, s)
			}
			sort.Strings(sl)
			rec := []string{c.Label, c.Role, strconv.Itoa(g.VMID), g.Type, g.Name, g.Node, g.Status,
				strconv.FormatBool(g.Template), strconv.FormatBool(g.Protect), strconv.Itoa(g.Tier), g.Group,
				strconv.Itoa(g.VCPUs), f2(float64(g.MemBytes) / (1 << 30)), f2(float64(g.ProvisionedBytes) / 1e9),
				f2(float64(g.UsedBytesEst) / 1e9), f2(g.DailyWriteBytes() / 1e9), f2(sizing.Mbps(g.WriteAvgBps)),
				f2(sizing.Mbps(g.WritePeakBps)), f2(g.HistoryDays), strings.Join(sl, " "), strings.Join(g.Networks, " "),
				strings.Join(g.Flags, " ")}
			for i := range rec {
				rec[i] = safeCell(rec[i])
			}
			_ = cw.Write(rec)
		}
	}
	cw.Flush()
	return buf.Bytes(), cw.Error()
}

func f2(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }

// safeCell stops spreadsheet programs from reading a cell as a formula.
func safeCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
