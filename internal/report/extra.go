package report

import (
	"sort"
	"strconv"
	"strings"

	"github.com/go-pdf/fpdf"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
)

// ---------- KVMDR lines ----------

// kvmdrLines are short notes on what KVMDR adds, each shown only when the
// customer's own data calls for it, at the end of the section it belongs to.
func (d *w) kvmdrLines(lines []string) {
	if len(lines) == 0 {
		return
	}
	h := 2.5 // keep the lines together on one page
	for _, l := range lines {
		h += float64(len(d.wrap(l, d.width100(), 8.6, strong)))*lineH(8.6) + 1
	}
	d.ensure(h)
	d.gap(2.5)
	for _, l := range lines {
		d.para(l, 8.6, strong, cAcc2)
		d.gap(1)
	}
}

// dirHead names one direction of protection, as in "px1 → pve".
func (d *w) dirHead(dir sizing.Direction) {
	d.ensure(18)
	d.gap(3)
	t := strings.Join(dir.FromSites, ", ") + "  →  " + strings.Join(dir.ToSites, ", ")
	if len(dir.ToSites) == 0 {
		t = strings.Join(dir.FromSites, ", ") + "  →  " + d.T("dia.no_dr")
	}
	d.color(cAcc2)
	d.draw(d.left, baseline(d.y, 11.5), fitText(d, t, d.width100(), 11.5, head), 11.5, head)
	d.y += lineH(11.5) + 0.5
}

// ---------- names ----------

var osNames = map[string]string{
	"l26": "Linux", "l24": "Linux 2.4", "win11": "Windows 11, 2022, 2025", "win10": "Windows 10, 2016, 2019",
	"win8": "Windows 8, 2012", "win7": "Windows 7, 2008 R2", "w2k8": "Windows Vista, 2008", "wvista": "Windows Vista",
	"w2k3": "Windows 2003", "w2k": "Windows 2000", "wxp": "Windows XP", "solaris": "Solaris",
}

// osLabel is what the guest agent reports, or else what Proxmox was told.
func (d *w) osLabel(g *model.Guest) string {
	if g.OSName != "" {
		return g.OSName
	}
	if n := osNames[g.OSType]; n != "" {
		return n
	}
	if g.Type == "lxc" && g.OSType != "" {
		return g.OSType
	}
	return d.T("fit.unknown")
}

var storageNames = map[string]string{
	"lvmthin": "LVM thin", "lvm": "LVM", "zfspool": "ZFS", "zfs": "ZFS over iSCSI", "rbd": "Ceph RBD", "cephfs": "CephFS",
	"dir": "Directory", "nfs": "NFS", "cifs": "SMB", "iscsi": "iSCSI", "iscsidirect": "iSCSI", "glusterfs": "GlusterFS",
	"btrfs": "Btrfs", "pbs": "Proxmox Backup Server",
}

func storageName(t string) string {
	if n := storageNames[t]; n != "" {
		return n
	}
	return t
}

// guestStorageTypes are the kinds of storage a cluster keeps guest disks on.
func guestStorageTypes(c *model.Cluster) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range c.Storages {
		if !strings.Contains(s.Content, "images") && !strings.Contains(s.Content, "rootdir") {
			continue
		}
		n := storageName(s.Type)
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// ---------- network connectivity diagram ----------

type bridgeRow struct {
	name      string
	vlans     []string
	guests    int
	unmatched bool
}

type siteBox struct {
	eyebrow, title string
	lines          []string
	bridges        []bridgeRow
	more           int
	dashed         bool
	bridgeSet      map[string]bool
	// countKey labels the guest count on each bridge: protected guests at
	// production, running guests at a DR site.
	countKey string
}

const maxBridges = 8

// bridgesOf lists a cluster's bridges with the guests on each. counted picks the
// guests to count: protected ones at production, every running one at a DR site.
func bridgesOf(c *model.Cluster, nodes map[string]bool, counted func(*model.Guest) bool) ([]bridgeRow, map[string]bool) {
	rows := map[string]*bridgeRow{}
	set := map[string]bool{}
	get := func(name string) *bridgeRow {
		if rows[name] == nil {
			rows[name] = &bridgeRow{name: name}
		}
		return rows[name]
	}
	for _, n := range c.Nodes {
		if nodes != nil && !nodes[n.Name] {
			continue
		}
		for _, b := range n.Bridges {
			get(b.Name)
			set[b.Name] = true
		}
	}
	for gi := range c.Guests {
		g := &c.Guests[gi]
		if g.Template || !counted(g) || (nodes != nil && !nodes[g.Node]) {
			continue
		}
		on := map[string]bool{}
		for _, nic := range g.NICs {
			if nic.Bridge == "" {
				continue
			}
			row := get(nic.Bridge)
			if !on[nic.Bridge] {
				row.guests++
				on[nic.Bridge] = true
			}
			if nic.VLAN != "" && !contains(row.vlans, nic.VLAN) {
				row.vlans = append(row.vlans, nic.VLAN)
			}
		}
		if len(g.NICs) == 0 { // data from an older read: networks only
			for _, n := range g.Networks {
				br, tag, _ := strings.Cut(n, ".")
				row := get(br)
				if !on[br] {
					row.guests++
					on[br] = true
				}
				if tag != "" && !contains(row.vlans, tag) {
					row.vlans = append(row.vlans, tag)
				}
			}
		}
	}
	out := make([]bridgeRow, 0, len(rows))
	for _, r := range rows {
		sort.Slice(r.vlans, func(i, j int) bool { return natLess(r.vlans[i], r.vlans[j]) })
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].guests > 0) != (out[j].guests > 0) {
			return out[i].guests > 0
		}
		return natLess(out[i].name, out[j].name)
	})
	return out, set
}

func natLess(a, b string) bool {
	na, ea := strconv.Atoi(a)
	nb, eb := strconv.Atoi(b)
	if ea == nil && eb == nil {
		return na < nb
	}
	if len(a) != len(b) && strings.TrimRight(a, "0123456789") == strings.TrimRight(b, "0123456789") {
		return len(a) < len(b)
	}
	return a < b
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func (d *w) clusterBox(c *model.Cluster, counted func(*model.Guest) bool, countKey string, extra []string) siteBox {
	b := siteBox{eyebrow: d.T("role."+c.Role) + " · Proxmox VE " + c.Version, title: c.Label, countKey: countKey}
	var threads int
	var mem float64
	for _, n := range c.Nodes {
		threads += n.Threads
		mem += float64(n.MemTotal)
	}
	b.lines = append(b.lines, d.F("dia.nodes", len(c.Nodes), threads, fmtGiB(mem)))
	b.lines = append(b.lines, extra...)
	if st := guestStorageTypes(c); len(st) > 0 {
		b.lines = append(b.lines, d.F("dia.storage", strings.Join(st, ", ")))
	}
	b.bridges, b.bridgeSet = bridgesOf(c, nil, counted)
	return b
}

// diagram draws how the sites connect: each site's nodes and bridges, the VLANs and
// guests on each bridge, the link, bridges matched by name and the repository.
// It shows no addresses.
func (d *w) diagram(r *model.Report, plan sizing.Plan) {
	dir := plan.Dirs[0]
	prot := map[*model.Guest]bool{}
	for _, p := range sizing.Protected(r) {
		prot[p.Guest] = true
	}
	isProt := func(g *model.Guest) bool { return prot[g] }
	running := func(g *model.Guest) bool { return g.Status == "running" }

	var left, right []siteBox
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		if c.Role != model.RoleProduction {
			continue
		}
		var n int
		var data float64
		for gi := range c.Guests {
			if prot[&c.Guests[gi]] {
				n++
				data += float64(c.Guests[gi].UsedBytesEst)
			}
		}
		left = append(left, d.clusterBox(c, isProt, "dia.guests", []string{d.F("dia.protected", n, fmtBytes(data))}))
	}
	switch dir.Fit.Mode {
	case "cluster":
		for ci := range r.Clusters {
			c := &r.Clusters[ci]
			if c.Role != model.RoleDR {
				continue
			}
			var free float64
			for _, n := range c.Nodes {
				if n.MemTotal > n.MemUsed {
					free += float64(n.MemTotal - n.MemUsed)
				}
			}
			right = append(right, d.clusterBox(c, running, "dia.running", []string{d.F("dia.free_ram", fmtGiB(free))}))
		}
	case "nodes":
		b := siteBox{eyebrow: d.T("p.dr_nodes"), title: d.T("p.dr_nodes"), bridgeSet: map[string]bool{}}
		var names []string
		var free float64
		for _, n := range dir.Fit.Nodes {
			names = append(names, n.Name)
			free += n.MemFree
		}
		b.title = strings.Join(names, ", ")
		b.lines = []string{d.F("dia.free_ram", fmtGiB(free))}
		on := map[string]bool{}
		for _, n := range dir.Fit.Nodes {
			on[n.Name] = true
		}
		for ci := range r.Clusters {
			c := &r.Clusters[ci]
			if c.Role != model.RoleProduction {
				continue
			}
			rows, set := bridgesOf(c, on, func(*model.Guest) bool { return false })
			for _, row := range rows {
				if set[row.name] && !b.bridgeSet[row.name] {
					b.bridges = append(b.bridges, row)
					b.bridgeSet[row.name] = true
				}
			}
		}
		right = append(right, b)
	default:
		b := siteBox{eyebrow: d.T("role.dr"), title: d.T("dia.no_dr"), dashed: true}
		if rq := dir.Fit.Req; rq != nil {
			b.lines = []string{d.T("req.mem") + " " + fmtGiB(rq.MemBytes), d.T("tile.dr") + " " + fmtBytes(rq.TargetBytes)}
			for _, n := range rq.Networks {
				b.bridges = append(b.bridges, bridgeRow{name: n})
			}
		}
		right = append(right, b)
	}
	// Bridges with guests on one side and no bridge of that name on the other need a mapping.
	mark := func(boxes []siteBox, other []siteBox) {
		known := map[string]bool{}
		for _, o := range other {
			for n := range o.bridgeSet {
				known[n] = true
			}
		}
		if len(known) == 0 {
			return // nothing read at the other side, so nothing to say
		}
		for bi := range boxes {
			for ri := range boxes[bi].bridges {
				row := &boxes[bi].bridges[ri]
				row.unmatched = row.guests > 0 && !known[row.name]
			}
		}
	}
	mark(left, right)
	if plan.Both() {
		mark(right, left)
	}
	for _, bs := range [][]siteBox{left, right} {
		for i := range bs {
			if len(bs[i].bridges) > maxBridges {
				bs[i].more = len(bs[i].bridges) - maxBridges
				bs[i].bridges = bs[i].bridges[:maxBridges]
			}
		}
	}
	more := 0
	if len(left) > 2 {
		more += len(left) - 2
		left = left[:2]
	}
	if len(right) > 2 {
		more += len(right) - 2
		right = right[:2]
	}

	// Layout: production on the left, the DR side on the right, the link between.
	const (
		boxW   = 66.0
		headH  = 30.0
		rowH   = 6.2
		gapY   = 5.0
		repoH  = 17.0
		connH  = 6.0
		titleH = 8.0
	)
	lx, rx := d.left, d.right-boxW
	boxH := func(b siteBox) float64 {
		h := headH + float64(len(b.bridges))*rowH + 3
		if b.more > 0 {
			h += 5
		}
		return h
	}
	colH := func(bs []siteBox) float64 {
		var h float64
		for i, b := range bs {
			if i > 0 {
				h += gapY
			}
			h += boxH(b)
		}
		return h
	}
	lh, rh := colH(left), colH(right)+connH+repoH
	total := titleH + maxf(lh, rh) + 4
	if more > 0 {
		total += 5
	}
	d.ensure(total + 4)
	d.sub(d.T("dia.title"))
	y0 := d.y + 1

	drawBox := func(x, y float64, b siteBox) map[string]float64 {
		pos := map[string]float64{}
		h := boxH(b)
		pdf := d.pdf
		pdf.SetLineWidth(0.3)
		if b.dashed {
			d.stroke(cMuted)
			pdf.SetDashPattern([]float64{1.2, 1}, 0)
			pdf.RoundedRect(x, y, boxW, h, 2.4, "1234", "D")
			pdf.SetDashPattern([]float64{}, 0)
		} else {
			d.fill(cSoft)
			d.stroke(cLine)
			pdf.RoundedRect(x, y, boxW, h, 2.4, "1234", "FD")
		}
		d.color(cAcc)
		d.draw(x+4, y+5.6, fitText(d, b.eyebrow, boxW-8, 6.8, strong), 6.8, strong)
		d.color(cInk)
		d.draw(x+4, y+11.8, fitText(d, b.title, boxW-8, 11, head), 11, head)
		ly := y + 16.6
		for i, l := range b.lines {
			if i > 2 {
				break
			}
			d.color(cMuted)
			d.draw(x+4, ly, fitText(d, l, boxW-8, 7.2, body), 7.2, body)
			ly += 4.1
		}
		ry := y + headH
		for _, br := range b.bridges {
			rw := boxW - 6
			pdf.SetLineWidth(0.25)
			d.fill(rgb{0xff, 0xff, 0xff})
			if br.unmatched {
				d.stroke(cAcc)
			} else {
				d.stroke(cLine)
			}
			pdf.RoundedRect(x+3, ry, rw, rowH-1.2, 1.6, "1234", "FD")
			mid := ry + (rowH-1.2)/2
			d.color(cInk)
			nx := d.draw(x+5, mid+1.2, fitText(d, br.name, 20, 7.8, strong), 7.8, strong)
			right := ""
			switch {
			case br.unmatched:
				right = d.T("dia.needs_map")
			case br.guests > 0:
				key := b.countKey
				if key == "" {
					key = "dia.guests"
				}
				right = d.F(key, br.guests)
			}
			rwid := d.width(right, 6.8, strong)
			if right != "" {
				if br.unmatched {
					d.color(cAcc2)
				} else {
					d.color(cMuted)
				}
				d.draw(x+3+rw-2-rwid, mid+1.1, right, 6.8, strong)
			}
			if len(br.vlans) > 0 {
				d.color(cMuted)
				v := d.F("dia.vlans", strings.Join(br.vlans, ", "))
				room := x + 3 + rw - 2 - rwid - 2 - (nx + 2)
				if room > 6 {
					d.draw(nx+2, mid+1.1, fitText(d, v, room, 6.8, body), 6.8, body)
				}
			}
			pos[br.name] = mid
			ry += rowH
		}
		if b.more > 0 {
			d.color(cMuted)
			d.draw(x+4, ry+2.6, d.F("dia.more", b.more), 6.8, body)
		}
		return pos
	}
	var lpos, rpos map[string]float64
	y := y0
	for i, b := range left {
		p := drawBox(lx, y, b)
		if i == 0 {
			lpos = p
		}
		y += boxH(b) + gapY
	}
	y = y0
	var rBottom float64
	for i, b := range right {
		p := drawBox(rx, y, b)
		if i == 0 {
			rpos = p
		}
		rBottom = y + boxH(b)
		y += boxH(b) + gapY
	}

	// Bridges matched by name, when there is one site on each side.
	if len(left) == 1 && len(right) == 1 && !right[0].dashed {
		d.stroke(cMutedD)
		d.pdf.SetLineWidth(0.25)
		d.pdf.SetDashPattern([]float64{0.8, 0.8}, 0)
		for name, ly := range lpos {
			if ry, ok := rpos[name]; ok {
				d.pdf.Line(lx+boxW, ly, rx, ry)
			}
		}
		d.pdf.SetDashPattern([]float64{}, 0)
	}

	// The link between the sites, across the box heads.
	ay := y0 + headH/2 + 1
	ax1, ax2 := lx+boxW+2, rx-2
	d.stroke(cAcc)
	d.fill(cAcc)
	d.pdf.SetLineWidth(0.6)
	d.pdf.Line(ax1+1.5, ay, ax2-1.5, ay)
	arrowHead(d, ax2, ay, 1)
	if plan.Both() {
		arrowHead(d, ax1, ay, -1)
	}
	mid := (ax1 + ax2) / 2
	center := func(s string, yy, size float64, st style, c rgb) {
		s = fitText(d, s, ax2-ax1, size, st)
		d.color(c)
		d.draw(mid-d.width(s, size, st)/2, yy, s, size, st)
	}
	link := d.T("dia.link_unknown")
	if a := r.Answers; a.LinkMbps > 0 {
		link = fmtMbps(a.LinkMbps)
		if a.DistanceKm > 0 {
			link += " · " + fmtInt(int(a.DistanceKm)) + " km"
		}
	}
	center(link, ay-2.4, 7.6, strong, cInk)
	center(d.F("dia.avg", fmtMbps(dir.Store.AvgMbps)), ay+4.4, 6.8, body, cMuted)
	center(d.F("dia.peak", fmtMbps(sizing.Mbps(dir.Work.PeakBps))), ay+7.8, 6.8, body, cMuted)
	if plan.Both() {
		back := plan.Dirs[1]
		center(d.F("dia.back", fmtMbps(back.Store.AvgMbps)), ay+11.2, 6.8, body, cMuted)
	}

	// The repository, under the DR side.
	if rBottom > 0 {
		cx := rx + boxW/2
		d.stroke(cMutedD)
		d.pdf.SetLineWidth(0.3)
		d.pdf.Line(cx, rBottom, cx, rBottom+connH)
		ry := rBottom + connH
		d.fill(rgb{0xff, 0xff, 0xff})
		d.stroke(cLine)
		d.pdf.RoundedRect(rx, ry, boxW, repoH, 2.4, "1234", "FD")
		d.color(cAcc)
		d.draw(rx+4, ry+5.4, d.T("dia.repo"), 6.8, strong)
		info := sizing.Repo(r)
		kind := d.T("p.not_given")
		switch {
		case info.Found != nil:
			kind = d.F("dia.repo_found", info.Found.Storage, d.T("rtype."+info.Found.Type))
		case info.Kind != "" && info.Kind != "unsure":
			kind = d.T("repo." + info.Kind)
		}
		d.color(cInk)
		d.draw(rx+4, ry+10.4, fitText(d, kind, boxW-8, 8.6, strong), 8.6, strong)
		need := d.F("dia.repo_need", fmtBytes(plan.Store.Share))
		if info.Free >= 0 {
			need += " · " + d.F("dia.repo_free", fmtBytes(info.Free))
		}
		d.color(cMuted)
		d.draw(rx+4, ry+14.6, fitText(d, need, boxW-8, 7, body), 7, body)
	}
	d.y = y0 + maxf(lh, rh) + 2
	if more > 0 {
		d.color(cMuted)
		d.draw(d.left, d.y+3, d.F("dia.more_sites", more), 7, body)
		d.y += 5
	}
	d.gap(3)
}

// arrowHead draws a filled arrow head with its tip at x, pointing right (dir 1) or left (-1).
func arrowHead(d *w, x, y, dir float64) {
	l, h := 3.0, 1.7
	d.pdf.Polygon([]fpdf.PointType{{X: x, Y: y}, {X: x - dir*l, Y: y - h}, {X: x - dir*l, Y: y + h}}, "F")
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// ---------- readiness ----------

// readiness shows, for the protected VMs, the guest agent and, for Windows, the
// VirtIO drivers.
func (d *w) readiness(r *model.Report) {
	var vms []sizing.GuestRef
	for _, p := range sizing.Protected(r) {
		if p.Guest.Type == "qemu" {
			vms = append(vms, p)
		}
	}
	if len(vms) == 0 {
		return
	}
	d.sub(d.T("p.agent"))
	count := map[string]int{}
	for _, p := range vms {
		count[p.Guest.Agent]++
	}
	d.para(d.F("p.agent_counts", count["installed"], count["not_answering"], count["not_enabled"], count["stopped"]+count["not_checked"]+count[""]), 8.8, body, cInk)
	d.para(d.T("p.agent_note"), 8.4, body, cMuted)
	d.gap(1)
	var rows [][]string
	for _, p := range vms {
		g := p.Guest
		rows = append(rows, []string{guestName(g), p.Cluster.Label, d.osLabel(g), d.agentText(g)})
	}
	d.table([]col{{d.T("col.guest"), 30, 'L'}, {d.T("col.cluster"), 16, 'L'}, {d.T("col.os"), 30, 'L'}, {d.T("col.agent"), 24, 'L'}}, capRows(d, rows, 60, 4), tableOpts{size: 7.8})

	var win [][]string
	var verdict []string
	for _, p := range vms {
		g := p.Guest
		if !g.Windows {
			continue
		}
		var models []string
		for _, n := range g.NICs {
			m := n.Model
			if m == "virtio" {
				m = "VirtIO"
			}
			if m != "" && !contains(models, m) {
				models = append(models, m)
			}
		}
		nics := strings.Join(models, ", ")
		if nics == "" {
			nics = d.T("none")
		}
		bus := d.T("fit.unknown")
		if g.BootBus != "" {
			bus = d.T("bus." + g.BootBus)
		}
		v := g.VirtIO
		if v == "" {
			v = "unknown"
		}
		win = append(win, []string{guestName(g), d.osLabel(g), bus, nics, d.agentText(g), d.T("virtio." + v)})
		verdict = append(verdict, v)
	}
	if len(win) > 0 {
		d.sub(d.T("p.windows"))
		d.para(d.T("p.windows_note"), 8.4, body, cMuted)
		d.gap(1)
		d.table([]col{{d.T("col.guest"), 22, 'L'}, {d.T("col.os"), 22, 'L'}, {d.T("col.boot"), 14, 'L'}, {d.T("col.nics"), 12, 'L'}, {d.T("col.agent"), 16, 'L'}, {d.T("col.virtio"), 14, 'L'}},
			capRows(d, win, 40, 6), tableOpts{size: 7.8, style: func(ri, ci int) (cellStyle, bool) {
				if ci == 5 && ri < len(verdict) {
					c := cMuted
					switch verdict[ri] {
					case "yes":
						c = cGood
					case "missing":
						c = cAcc2
					}
					return cellStyle{st: strong, color: c}, true
				}
				return cellStyle{}, false
			}})
	}
}

func (d *w) agentText(g *model.Guest) string {
	a := g.Agent
	if a == "" {
		a = "not_checked"
	}
	return d.T("agent." + a)
}

// haGuests lists the guests HA manages, with what stops HA from moving them.
func (d *w) haGuests(r *model.Report) {
	var rows [][]string
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		if len(c.HA) == 0 {
			continue
		}
		state := map[string]string{}
		for _, h := range c.HA {
			state[h.SID] = h.State
		}
		for gi := range c.Guests {
			g := &c.Guests[gi]
			sid := map[string]string{"qemu": "vm:", "lxc": "ct:"}[g.Type] + strconv.Itoa(g.VMID)
			st, ok := state[sid]
			if !ok {
				continue
			}
			var types []string
			for _, v := range g.Volumes {
				if v.StorageType != "" && !contains(types, storageName(v.StorageType)) {
					types = append(types, storageName(v.StorageType))
				}
			}
			note := ""
			for _, f := range g.Flags {
				if f == "ha_no_repl" || f == "ha_local" {
					note = d.T("flag." + f)
				}
			}
			rules := strings.Join(g.HARules, ", ")
			rows = append(rows, []string{guestName(g), c.Label, st, rules, strings.Join(types, ", "), note})
		}
	}
	if len(rows) == 0 {
		return
	}
	d.table([]col{{d.T("col.guest"), 24, 'L'}, {d.T("col.cluster"), 14, 'L'}, {d.T("col.state"), 10, 'L'}, {d.T("col.ha_rules"), 16, 'L'}, {d.T("col.storage"), 16, 'L'}, {d.T("col.notes"), 20, 'L'}},
		capRows(d, rows, 40, 6), tableOpts{size: 7.8, style: func(ri, ci int) (cellStyle, bool) {
			if ci == 5 {
				return cellStyle{st: strong, color: cAcc2}, true
			}
			return cellStyle{}, false
		}})
}

// backupTools are the answers to "what protects these guests today" that are backup products.
var backupTools = map[string]bool{"Proxmox Backup Server": true, "Veeam": true, "NAKIVO": true, "Vinchin": true, "Commvault": true, "Bacula": true}

// protectionLines are the KVMDR lines for section 02.
func (d *w) protectionLines(r *model.Report) []string {
	var jobs, repl, ha, ceph bool
	for _, c := range r.Clusters {
		if c.Role != model.RoleProduction {
			continue
		}
		jobs = jobs || len(c.BackupJobs) > 0
		repl = repl || len(c.Replication) > 0
		ha = ha || len(c.HA) > 0
		ceph = ceph || c.Ceph != nil
	}
	var out []string
	if !jobs && !repl {
		out = append(out, d.T("mkt.no_jobs"))
	}
	if repl {
		out = append(out, d.T("mkt.repl"))
	}
	if ha {
		out = append(out, d.T("mkt.ha"))
	}
	if ceph {
		out = append(out, d.T("mkt.ceph"))
	}
	var tools []string
	for _, t := range r.Answers.CurrentTools {
		if backupTools[t] {
			tools = append(tools, t)
		}
	}
	switch len(tools) {
	case 0:
	case 1:
		out = append(out, d.F("mkt.backup_one", tools[0]))
	default:
		out = append(out, d.F("mkt.backup_many", d.andList(tools)))
	}
	return out
}

// andList joins names the way each language lists them.
func (d *w) andList(xs []string) string {
	if len(xs) < 2 {
		return strings.Join(xs, "")
	}
	switch d.lang {
	case "ja":
		return strings.Join(xs, "、")
	case "ko":
		return strings.Join(xs, ", ")
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// answerLines are the KVMDR lines for the answers.
func (d *w) answerLines(r *model.Report) []string {
	a := r.Answers
	var out []string
	for _, t := range []string{a.RTOTier1, a.RTOTier2, a.RTOTier3} {
		if t == "15m" || t == "1h" {
			out = append(out, d.T("mkt.rto"))
			break
		}
	}
	if len(a.Compliance) > 0 {
		out = append(out, d.T("mkt.rules"))
	}
	if a.ReIP == "yes" {
		out = append(out, d.T("mkt.reip"))
	}
	return out
}

// bothLine offers protection back to production when the DR site runs guests of its own.
func (d *w) bothLine(r *model.Report, plan sizing.Plan) []string {
	if plan.Both() {
		return nil
	}
	var dr, prod []string
	has := false
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		switch c.Role {
		case model.RoleProduction:
			prod = append(prod, c.Label)
		case model.RoleDR:
			dr = append(dr, c.Label)
			for _, g := range c.Guests {
				if !g.Template && g.Status == "running" {
					has = true
				}
			}
		}
	}
	if !has || len(dr) == 0 || len(prod) == 0 {
		return nil
	}
	return []string{d.F("mkt.both", d.andList(dr), d.andList(prod))}
}

// repoSub is the line under the repository tile: the storage it lives on when it
// exists now, the planned kind, or the kinds it can be.
func (d *w) repoSub(info sizing.RepoInfo) string {
	switch {
	case info.Found != nil:
		return info.Found.Storage + " · " + d.T("rtype."+info.Found.Type)
	case info.Kind != "" && info.Kind != "unsure":
		return d.T("repo." + info.Kind)
	}
	return "NFS · iSCSI · FC"
}

// repoAnswer is the repository answer as the report lists it.
func (d *w) repoAnswer(r *model.Report) (where, free string) {
	info := sizing.Repo(r)
	switch {
	case info.Found != nil:
		where = d.F("repo.found", info.Found.Storage, info.Found.ClusterLabel, d.T("rtype."+info.Found.Type))
		free = d.T("repo.free_unknown")
		if info.Free >= 0 {
			free = d.F("repo.free_found", fmtBytes(info.Free))
		}
	case info.State == sizing.RepoPlanned:
		where = d.T("repo.planned")
		if k := info.Kind; k != "" {
			where = d.T("repo."+k) + " · " + where
		}
		free = d.T("p.not_given")
		if info.Free >= 0 {
			free = fmtBytes(info.Free)
		}
	default:
		where, free = d.T("p.not_given"), d.T("p.not_given")
	}
	return where, free
}
