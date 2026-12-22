package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"

	"github.com/ravi-gitprime/kvmdr-discover/internal/assets"
	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
	"github.com/ravi-gitprime/kvmdr-discover/internal/vmware"
)

// Attachment names inside the migration PDF.
const (
	MigDataFile = "migrator-plan.json"
	MigVMsFile  = "migrator-vms.csv"
)

// PrepareMig is the report as it goes out: a copy, anonymised if asked, with
// every VM's plan worked out. src is not changed.
func PrepareMig(src *model.MigReport, opt Options) (*model.MigReport, error) {
	r, err := cloneMig(src)
	if err != nil {
		return nil, err
	}
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	r.Tool, r.Version, r.Language, r.GeneratedAt = "KVMDR Discover for Migrator", opt.Version, i18n.Norm(opt.Lang), now.UTC()
	if r.Anonymised {
		anonymiseMig(r)
	}
	vmware.PlanAll(r)
	return r, nil
}

// BuildMig makes the migration readiness PDF. src is not changed.
func BuildMig(src *model.MigReport, opt Options) ([]byte, error) {
	r, err := PrepareMig(src, opt)
	if err != nil {
		return nil, err
	}
	lang, now := r.Language, r.GeneratedAt
	js, err := MigJSON(r)
	if err != nil {
		return nil, err
	}
	csvData, err := MigCSV(r)
	if err != nil {
		return nil, err
	}

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(16, 18, 16)
	pdf.SetAutoPageBreak(false, 0)
	pdf.SetCompression(true)
	registerFonts(pdf)
	d := &w{pdf: pdf, lang: lang, left: 16, right: 194, top: 18, bottom: 278, title: "m.p.title", tool: "KVMDR Discover for Migrator"}
	pdf.SetTitle(d.T("m.p.title"), true)
	pdf.SetAuthor("KVMDR Discover for Migrator", true)
	pdf.SetCreator("KVMDR Discover for Migrator "+opt.Version, true)
	pdf.SetProducer("KVMDR Discover", true)
	if r.Settings.Company != "" {
		pdf.SetSubject(r.Settings.Company, true)
	}
	pdf.SetCreationDate(now.UTC())
	pdf.SetModificationDate(now.UTC())
	pdf.SetLang(map[string]string{"en": "en", "ja": "ja", "ko": "ko"}[lang])
	pdf.SetAttachments([]fpdf.Attachment{
		{Content: js, Filename: MigDataFile, Description: "KVMDR Migrator plan"},
		{Content: csvData, Filename: MigVMsFile, Description: "KVMDR Migrator VM list"},
	})
	for _, name := range []string{"logo-white.png", "logo-black.png"} {
		pdf.RegisterImageOptionsReader(name, fpdf.ImageOptions{ImageType: "PNG"}, bytes.NewReader(assets.Must(name)))
	}

	t := vmware.Sum(r)
	fit, tc := vmware.TargetFit(r)
	d.migCover(r, t, fit)
	d.newPage()
	d.migSource(r)
	d.migTypes(r, t)
	d.migVMs(r)
	d.migReadiness(r)
	d.migIssues(r)
	d.migSync(r)
	d.migTarget(r, fit, tc, t)
	d.migReadPath(r)
	d.migMethod(r)
	d.migNext()
	d.footers(opt.Version)

	if err := pdf.Error(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cloneMig(r *model.MigReport) (*model.MigReport, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var out model.MigReport
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// anonymiseMig replaces VM, host, cluster and vCenter names, and drops IP
// addresses and guest host names. Datastore and network names stay.
func anonymiseMig(r *model.MigReport) {
	r.Anonymised = true
	for si := range r.Sources {
		vc := &r.Sources[si]
		vc.Label = "vCenter " + letters(si)
		vc.Name = ""
		hostMap := map[string]string{}
		clMap := map[string]string{}
		for ci := range vc.Clusters {
			n := fmt.Sprintf("Cluster %s%d", letters(si), ci+1)
			clMap[vc.Clusters[ci].Name] = n
			vc.Clusters[ci].Name = n
		}
		for hi := range vc.Hosts {
			n := fmt.Sprintf("esx-%s%d", letters(si), hi+1)
			hostMap[vc.Hosts[hi].Name] = n
			vc.Hosts[hi].Name = n
			vc.Hosts[hi].Cluster = clMap[vc.Hosts[hi].Cluster]
		}
		for di := range vc.Datastores {
			for k, h := range vc.Datastores[di].Hosts {
				vc.Datastores[di].Hosts[k] = hostMap[h]
			}
		}
		for vi := range vc.VMs {
			vm := &vc.VMs[vi]
			vm.Name = fmt.Sprintf("VM %s%03d", letters(si), vi+1)
			vm.Host, vm.Cluster = hostMap[vm.Host], clMap[vm.Cluster]
			vm.IPs, vm.Hostname, vm.UUID = nil, "", ""
			for ni := range vm.NICs {
				vm.NICs[ni].MAC = ""
			}
		}
	}
	for ti := range r.Targets {
		c := &r.Targets[ti]
		c.Label = "Proxmox " + letters(ti)
		for ni := range c.Nodes {
			c.Nodes[ni].Name = fmt.Sprintf("pve-%s%d", letters(ti), ni+1)
		}
		c.Guests = nil
	}
}

// MigJSON is the report with every VM's plan, for the Migrator to read.
func MigJSON(r *model.MigReport) ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// MigCSV lists every VM with its plan.
func MigCSV(r *model.MigReport) ([]byte, error) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"vcenter", "vm_id", "name", "include", "method", "read_path", "power_state", "template", "os_family", "guest_os",
		"firmware", "secure_boot", "vtpm", "cbt", "hw_version", "vcpus", "memory_gib", "provisioned_gb", "used_gb", "copy_gb", "target_gb",
		"disks", "thin_disks", "thick_disks", "datastore_types", "vsan", "controllers", "nic_types", "networks", "snapshots", "tools",
		"write_avg_mbps", "write_peak_mbps", "history_days", "first_copy_hours", "delta_per_sync_gb", "cutover_minutes",
		"drivers", "target_bus", "target_nic", "blockers", "notes", "cluster", "host", "ips"})
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			var thin, thick int
			dsTypes, ctrls, nicT, nets := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
			for _, dk := range vm.Disks {
				if dk.Provisioning == "thin" {
					thin++
				} else {
					thick++
				}
				dsTypes[dk.DSType] = true
				ctrls[dk.Controller] = true
			}
			for _, n := range vm.NICs {
				nicT[n.Type] = true
				nets[n.Network] = true
			}
			p := vm.Plan
			rec := []string{vc.Label, vm.ID, vm.Name, strconv.FormatBool(vm.Include), p.Method, p.ReadPath, vm.PowerState, strconv.FormatBool(vm.Template),
				vm.OSFamily, vm.GuestName, vm.Firmware, strconv.FormatBool(vm.SecureBoot), strconv.FormatBool(vm.VTPM), strconv.FormatBool(vm.CBT), vm.HWVersion,
				strconv.Itoa(vm.VCPUs), f2(float64(vm.MemBytes) / (1 << 30)), f2(float64(vm.ProvisionedBytes) / 1e9), f2(float64(vm.UsedBytes) / 1e9),
				f2(float64(p.CopyBytes) / 1e9), f2(float64(p.TargetBytes) / 1e9), strconv.Itoa(len(vm.Disks)), strconv.Itoa(thin), strconv.Itoa(thick),
				setStr(dsTypes), strconv.FormatBool(p.VSAN), setStr(ctrls), setStr(nicT), setStr(nets), strconv.Itoa(vm.Snapshots), vm.Tools,
				f2(sizing.Mbps(vm.WriteAvgBps)), f2(sizing.Mbps(vm.WritePeakBps)), f2(vm.HistoryDays), f2(p.FirstHours), f2(p.DeltaBytes / 1e9), f2(p.CutoverMin),
				p.Drivers, p.TargetBus, p.TargetNIC, strings.Join(p.Blockers, " "), strings.Join(p.Notes, " "), vm.Cluster, vm.Host, strings.Join(vm.IPs, " ")}
			for i := range rec {
				rec[i] = safeCell(rec[i])
			}
			_ = cw.Write(rec)
		}
	}
	cw.Flush()
	return buf.Bytes(), cw.Error()
}

func setStr(m map[string]bool) string {
	var out []string
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (d *w) migCover(r *model.MigReport, t vmware.Totals, fit sizing.Fit) {
	d.pdf.AddPage()
	pdf := d.pdf
	band := 96.0
	d.fill(cNight)
	pdf.Rect(0, 0, 210, band, "F")
	pdf.RadialGradient(0, 0, 210, band, cGlow[0], cGlow[1], cGlow[2], cNight[0], cNight[1], cNight[2], 0.9, 0.98, 0.9, 0.98, 0.62)
	pdf.SetLineWidth(0.1)
	pdf.SetDrawColor(0x15, 0x19, 0x1f)
	for x := 0.0; x <= 210; x += 8 {
		pdf.Line(x, 0, x, band*0.7)
	}
	for y := 0.0; y <= band*0.7; y += 8 {
		pdf.Line(0, y, 210, y)
	}
	pdf.ImageOptions("logo-white.png", 16, 15, 40, 0, false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "")
	pill := "DISCOVER FOR MIGRATOR"
	pw := d.width(pill, 6.8, strong) + 6.8*0.45*float64(len(pill)) + 7
	pdf.SetDrawColor(0x9a, 0x4a, 0x2a)
	pdf.SetLineWidth(0.3)
	pdf.RoundedRect(194-pw, 15.5, pw, 7.4, 3.7, "1234", "D")
	d.color(rgb{0xf6, 0xb3, 0x94})
	d.drawSpaced(194-pw+3.5, 20.6, pill, 6.8, strong, 0.45)

	d.y = 44
	d.color(rgb{0xff, 0xff, 0xff})
	for _, line := range d.wrap(d.T("m.p.title"), 178, 25, head) {
		d.draw(16, baseline(d.y, 25), line, 25, head)
		d.y += lineH(25) * 0.98
	}
	d.gap(3)
	who := r.Settings.Company
	if who == "" {
		who = d.T("p.not_given")
	}
	d.paraAt(16, 170, d.F("p.for_x", who)+"   ·   "+fmtDate(d.lang, r.GeneratedAt), 10.5, body, cMutedD)

	d.y = band + 10
	d.eyebrow(16, baseline(d.y, 7), d.T("p.summary"), cAcc)
	d.y += 6
	status := fit.Overall()
	statusText, statusColor := d.T("fit."+status), statusRGB(status)
	if fit.Mode == "none" {
		statusText, statusColor = d.T("m.fit.none"), cMuted
	}
	tgt := ""
	for _, c := range r.Targets {
		if c.ID == r.Settings.TargetID || tgt == "" {
			tgt = c.Label
		}
	}
	tiles := []struct {
		label, value, sub string
		c                 rgb
	}{
		{d.T("m.tile.vms"), fmtInt(t.VMs), d.F("m.tile.vms_sub", t.Windows, t.Linux, t.Other), cInk},
		{d.T("m.tile.warm"), fmtInt(t.Warm), d.T("m.tile.warm_sub"), cGood},
		{d.T("m.tile.cold"), fmtInt(t.Cold), d.T("m.tile.cold_sub"), cInk},
		{d.T("m.tile.blocked"), fmtInt(t.Blocked), d.T("m.tile.blocked_sub"), map[bool]rgb{true: cAcc2, false: cInk}[t.Blocked > 0]},
		{d.T("m.tile.copy"), fmtBytes(t.Copy), d.F("m.tile.copy_sub", fmtBytes(t.Provisioned)), cInk},
		{d.T("m.tile.target"), fmtBytes(t.Target), d.T("m.tile.target_sub"), cInk},
		{d.T("m.tile.time"), d.duration(t.FirstHours), d.F("m.tile.time_sub", fmtMbps(r.Settings.LinkMbps)), cInk},
		{d.T("m.tile.vsan"), fmtInt(t.VSAN), d.T("m.tile.vsan_sub"), cInk},
		{d.T("m.tile.fit"), statusText, tgt, statusColor},
	}
	tw, th, g := (178.0-8)/3, 27.0, 4.0
	for i, x := range tiles {
		tx := 16 + float64(i%3)*(tw+g)
		ty := d.y + float64(i/3)*(th+g)
		d.fill(cSoft)
		pdf.RoundedRect(tx, ty, tw, th, 2.2, "1234", "F")
		d.color(cMuted)
		d.draw(tx+4.5, ty+7, fitText(d, x.label, tw-9, 7.6, strong), 7.6, strong)
		d.color(x.c)
		d.draw(tx+4.5, ty+17.2, fitText(d, x.value, tw-9, 17, head), 17, head)
		d.color(cMuted)
		d.draw(tx+4.5, ty+23.2, fitText(d, x.sub, tw-9, 7.2, body), 7.2, body)
	}
	d.y += 3*th + 2*g + 9
	d.eyebrow(16, baseline(d.y, 7), d.T("m.p.offer"), cAcc)
	d.y += 5.5
	d.para(d.T("m.p.offer_text"), 9, body, cInk)
	if r.Anonymised {
		d.gap(1)
		d.para(d.T("m.p.anon_note"), 8, body, cMuted)
	}
	d.y = maxf(d.y+4, 254)
	d.paraAt(16, 178, d.T("m.legal.readonly"), 8.4, body, cMuted)
	d.y = maxf(d.y+1.5, 262)
	d.paraAt(16, 178, d.T("m.p.next1"), 8.4, body, cMuted)
}

func (d *w) migSource(r *model.MigReport) {
	d.section(1, d.T("m.sec.source"))
	var rows [][]string
	for _, vc := range r.Sources {
		name := vc.Name
		if name == "" {
			name = vc.APIType
		}
		rows = append(rows, []string{vc.Label, name, vc.Version, vc.Build, strconv.Itoa(len(vc.Hosts)), strconv.Itoa(len(vc.Datastores)), strconv.Itoa(len(vc.VMs))})
	}
	d.table([]col{{d.T("col.name"), 18, 'L'}, {d.T("m.col.product"), 34, 'L'}, {d.T("m.col.version"), 10, 'L'}, {d.T("m.col.build"), 11, 'L'}, {d.T("m.col.hosts"), 8, 'R'}, {d.T("m.col.datastores"), 11, 'R'}, {d.T("m.col.vms"), 8, 'R'}}, rows, tableOpts{})

	d.sub(d.T("m.p.clusters"))
	rows = nil
	for _, vc := range r.Sources {
		for _, c := range vc.Clusters {
			rows = append(rows, []string{vc.Label, c.Name, strconv.Itoa(c.Hosts), yesNo(d, c.VSAN), yesNo(d, c.DRS), yesNo(d, c.HA)})
		}
	}
	if len(rows) == 0 {
		d.para(d.T("m.p.no_clusters"), 8.6, body, cMuted)
	} else {
		d.table([]col{{d.T("m.col.vcenter"), 18, 'L'}, {d.T("col.cluster"), 26, 'L'}, {d.T("m.col.hosts"), 9, 'R'}, {"vSAN", 9, 'L'}, {"DRS", 9, 'L'}, {"HA", 9, 'L'}}, rows, tableOpts{})
	}

	d.sub(d.T("m.p.hosts"))
	rows = nil
	for _, vc := range r.Sources {
		for _, h := range vc.Hosts {
			name := h.Name
			if !h.Connected {
				name += " (" + d.T("m.disconnected") + ")"
			} else if h.Maintenance {
				name += " (" + d.T("m.maintenance") + ")"
			}
			cl := h.Cluster
			if cl == "" {
				cl = d.T("m.standalone")
			}
			rows = append(rows, []string{name, cl, "ESXi " + h.Version, h.Build, CPUName(h.CPUModel), intOr(h.Threads), fmtGiB(float64(h.MemBytes))})
		}
	}
	d.table([]col{{d.T("col.node"), 18, 'L'}, {d.T("col.cluster"), 13, 'L'}, {d.T("m.col.version"), 11, 'L'}, {d.T("m.col.build"), 10, 'L'}, {d.T("col.cpu"), 30, 'L'}, {d.T("col.threads"), 8, 'R'}, {d.T("col.ram"), 10, 'R'}}, rows, tableOpts{})

	d.sub(d.T("m.p.datastores"))
	rows = nil
	for _, vc := range r.Sources {
		for _, ds := range vc.Datastores {
			rows = append(rows, []string{ds.Name, ds.Type, strconv.Itoa(len(ds.Hosts)), fmtBytes(float64(ds.Capacity)), fmtBytes(float64(ds.Capacity - min(ds.Free, ds.Capacity))), fmtBytes(float64(ds.Free)), d.T("m.read." + dsRead(ds.Type))})
		}
	}
	d.table([]col{{d.T("col.storage"), 22, 'L'}, {d.T("col.stype"), 9, 'L'}, {d.T("m.col.hosts"), 8, 'R'}, {d.T("col.capacity"), 11, 'R'}, {d.T("col.space_used"), 11, 'R'}, {d.T("m.col.free"), 11, 'R'}, {d.T("m.col.read"), 26, 'L'}}, rows, tableOpts{})
}

func dsRead(t string) string {
	switch strings.ToLower(t) {
	case "vsan":
		return "vsan"
	case "nfs", "nfs41":
		return "nfs"
	case "vvol":
		return "vvol"
	}
	return "vmfs"
}

// migTypes sets out the four kinds of migration and how many VMs each covers.
func (d *w) migTypes(r *model.MigReport, t vmware.Totals) {
	d.section(2, d.T("m.sec.types"))
	d.para(d.T("m.types.intro"), 9, body, cInk)
	d.gap(2)
	var thinDisks, thickDisks, cbtOn, vsanDisks int
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if !vm.Include {
				continue
			}
			if vm.CBT {
				cbtOn++
			}
			for _, dk := range vm.Disks {
				if dk.Provisioning == "thin" {
					thinDisks++
				} else {
					thickDisks++
				}
				if strings.EqualFold(dk.DSType, "vsan") {
					vsanDisks++
				}
			}
		}
	}
	rows := [][]string{
		{d.T("m.type.cold"), d.T("m.type.cold_how"), d.F("m.type.cold_n", t.Cold)},
		{d.T("m.type.thin"), d.T("m.type.thin_how"), d.F("m.type.thin_n", thinDisks, thickDisks)},
		{d.T("m.type.vsan"), d.T("m.type.vsan_how"), d.F("m.type.vsan_n", t.VSAN, vsanDisks)},
		{d.T("m.type.warm"), d.T("m.type.warm_how"), d.F("m.type.warm_n", t.Warm, cbtOn)},
	}
	d.table([]col{{d.T("m.col.type"), 16, 'L'}, {d.T("m.col.how"), 58, 'L'}, {d.T("m.col.here"), 26, 'L'}}, rows, tableOpts{size: 8.2, style: func(_, c int) (cellStyle, bool) {
		if c == 0 {
			return cellStyle{st: strong, color: cInk}, true
		}
		return cellStyle{}, false
	}})
	if t.Blocked > 0 {
		d.para(d.F("m.types.blocked", t.Blocked), 8.6, body, cAcc2)
	}
}

func methodText(d *w, m string) string { return d.T("m.method." + m) }

func (d *w) migVMs(r *model.MigReport) {
	d.section(3, d.T("m.sec.vms"))
	d.para(d.T("m.vms.intro"), 8.8, body, cMuted)
	d.gap(1.5)
	var rows [][]string
	var methods []string
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if !vm.Include {
				continue
			}
			var thin, thick int
			for _, dk := range vm.Disks {
				if dk.Provisioning == "thin" {
					thin++
				} else {
					thick++
				}
			}
			disks := fmt.Sprintf("%d / %d", thin, thick)
			ds := map[string]bool{}
			for _, dk := range vm.Disks {
				ds[dk.DSType] = true
			}
			rows = append(rows, []string{vm.Name, osShort(d, vm), d.T("m.power." + vm.PowerState), methodText(d, vm.Plan.Method), strconv.Itoa(vm.VCPUs), fmtGiB(float64(vm.MemBytes)),
				fmtBytes(float64(vm.ProvisionedBytes)), fmtBytes(float64(vm.Plan.CopyBytes)), disks, setStr(ds), yesNo(d, vm.CBT)})
			methods = append(methods, vm.Plan.Method)
		}
	}
	if len(rows) == 0 {
		d.para(d.T("m.vms.none"), 8.6, body, cMuted)
		return
	}
	d.table([]col{{d.T("col.name"), 17, 'L'}, {d.T("m.col.os"), 13, 'L'}, {d.T("col.state"), 9, 'L'}, {d.T("m.col.method"), 10, 'L'}, {d.T("col.vcpu"), 6, 'R'}, {d.T("col.ram"), 8, 'R'}, {d.T("col.provisioned"), 10, 'R'}, {d.T("m.col.copy"), 10, 'R'}, {d.T("m.col.thin_thick"), 8, 'R'}, {d.T("m.col.dstype"), 9, 'L'}, {"CBT", 8, 'L'}}, rows,
		tableOpts{size: 7.4, style: func(row, c int) (cellStyle, bool) {
			if c != 3 {
				return cellStyle{}, false
			}
			switch methods[row] {
			case vmware.Warm:
				return cellStyle{st: strong, color: cGood}, true
			case vmware.Blocked:
				return cellStyle{st: strong, color: cAcc2}, true
			}
			return cellStyle{st: strong, color: cInk}, true
		}})
}

// busName prints a target bus or NIC model.
func busName(s string) string {
	switch s {
	case "virtio_scsi":
		return "VirtIO SCSI"
	case "virtio":
		return "VirtIO"
	case "sata":
		return "SATA"
	case "e1000e":
		return "E1000E"
	}
	return s
}

func osShort(d *w, vm model.VM) string {
	n := vm.GuestName
	n = strings.TrimPrefix(n, "Microsoft ")
	n = strings.Replace(n, " (64-bit)", "", 1)
	n = strings.Replace(n, " (32-bit)", "", 1)
	if n == "" {
		n = d.T("m.os." + vm.OSFamily)
	}
	return n
}

// migReadiness is the per VM detail for conversion: firmware, boot, drivers, tools.
func (d *w) migReadiness(r *model.MigReport) {
	d.section(4, d.T("m.sec.ready"))
	d.para(d.T("m.ready.intro"), 8.8, body, cMuted)
	d.gap(1.5)
	var rows [][]string
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if !vm.Include {
				continue
			}
			fw := strings.ToUpper(vm.Firmware)
			if vm.Firmware == "efi" {
				fw = "UEFI"
				if vm.SecureBoot {
					fw += " + SB"
				}
			}
			ctrls, nics := map[string]bool{}, map[string]bool{}
			for _, dk := range vm.Disks {
				ctrls[dk.Controller] = true
			}
			for _, n := range vm.NICs {
				nics[n.Type] = true
			}
			rows = append(rows, []string{vm.Name, fw, yesNo(d, vm.VTPM), strings.TrimPrefix(vm.HWVersion, "vmx-"), setStr(ctrls) + " → " + busName(vm.Plan.TargetBus), setStr(nics) + " → " + busName(vm.Plan.TargetNIC),
				d.T("m.tools." + vm.Tools), strconv.Itoa(vm.Snapshots), d.T("m.drv." + vm.Plan.Drivers)})
		}
	}
	if len(rows) == 0 {
		return
	}
	d.table([]col{{d.T("col.name"), 14, 'L'}, {d.T("m.col.firmware"), 9, 'L'}, {"vTPM", 8, 'L'}, {d.T("m.col.hw"), 6, 'L'}, {d.T("m.col.disk_bus"), 15, 'L'}, {d.T("m.col.nic"), 14, 'L'}, {d.T("m.col.tools"), 10, 'L'}, {d.T("m.col.snaps"), 7, 'R'}, {d.T("m.col.drivers"), 17, 'L'}}, rows, tableOpts{size: 7.4})
}

// migIssues lists what stops or changes the migration of each VM.
func (d *w) migIssues(r *model.MigReport) {
	d.ensure(70) // keep the heading with the first rows of its table
	d.section(5, d.T("m.sec.issues"))
	type item struct {
		name  string
		lines []string
		bad   bool
	}
	var items []item
	count := map[string]int{}
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if !vm.Include || (len(vm.Plan.Blockers) == 0 && len(vm.Plan.Notes) == 0) {
				continue
			}
			it := item{name: vm.Name, bad: len(vm.Plan.Blockers) > 0}
			for _, b := range vm.Plan.Blockers {
				it.lines = append(it.lines, d.T("m."+b))
				count[b]++
			}
			for _, n := range vm.Plan.Notes {
				it.lines = append(it.lines, d.T("m."+n))
				count[n]++
			}
			items = append(items, it)
		}
	}
	if len(items) == 0 {
		d.para(d.T("m.issues.none"), 9, body, cInk)
		return
	}
	d.sub(d.T("m.issues.summary"))
	var keys []string
	for k := range count {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		bi, bj := strings.HasPrefix(keys[i], "b."), strings.HasPrefix(keys[j], "b.")
		if bi != bj {
			return bi
		}
		if count[keys[i]] != count[keys[j]] {
			return count[keys[i]] > count[keys[j]]
		}
		return keys[i] < keys[j]
	})
	var rows [][]string
	var bad []bool
	for _, k := range keys {
		kind := d.T("m.issue.note")
		if strings.HasPrefix(k, "b.") {
			kind = d.T("m.issue.blocker")
		}
		rows = append(rows, []string{kind, d.T("m." + k), strconv.Itoa(count[k])})
		bad = append(bad, strings.HasPrefix(k, "b."))
	}
	d.table([]col{{d.T("m.col.kind"), 12, 'L'}, {d.T("m.col.what"), 80, 'L'}, {d.T("m.col.vms"), 8, 'R'}}, rows, tableOpts{size: 7.8, style: func(row, c int) (cellStyle, bool) {
		if c == 0 && bad[row] {
			return cellStyle{st: strong, color: cAcc2}, true
		}
		return cellStyle{}, false
	}})
	d.sub(d.T("m.issues.by_vm"))
	rows, bad = nil, nil
	for _, it := range items {
		rows = append(rows, []string{it.name, "• " + strings.Join(it.lines, "\n• ")})
		bad = append(bad, it.bad)
	}
	d.table([]col{{d.T("col.name"), 18, 'L'}, {d.T("m.col.what"), 82, 'L'}}, rows, tableOpts{size: 7.6, style: func(row, c int) (cellStyle, bool) {
		if c == 0 {
			if bad[row] {
				return cellStyle{st: strong, color: cAcc2}, true
			}
			return cellStyle{st: strong, color: cInk}, true
		}
		return cellStyle{}, false
	}})
}

// migSync sizes warm migration: the first copy, each delta and the cutover.
func (d *w) migSync(r *model.MigReport) {
	d.section(6, d.T("m.sec.sync"))
	st := r.Settings
	d.para(d.F("m.sync.intro", fmtMbps(st.LinkMbps), st.SyncMinutes), 8.8, body, cInk)
	d.gap(1.5)
	var rows [][]string
	var noStats, usage int
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if !vm.Include || vm.Plan.Method == vmware.Blocked {
				continue
			}
			delta, cut := "", ""
			if vm.Plan.Method == vmware.Warm {
				delta = fmtBytes(vm.Plan.DeltaBytes)
				cut = d.minutes(vm.Plan.CutoverMin)
			}
			hist := ""
			if vm.HistoryDays > 0 {
				hist = d.F("m.days", round1(vm.HistoryDays))
				if vm.HistoryDays < 1 {
					hist = d.F("p.hours", round1(vm.HistoryDays*24))
				}
				hist += "\n" + d.T("m.src."+vm.RateSource)
				if vm.RateSource == vmware.RateUsage {
					usage++
				}
			} else if vm.Plan.Method == vmware.Warm {
				noStats++
			}
			rows = append(rows, []string{vm.Name, methodText(d, vm.Plan.Method), fmtBytes(float64(vm.Plan.CopyBytes)), d.duration(vm.Plan.FirstHours),
				fmtMbps(sizing.Mbps(vm.WriteAvgBps)), fmtMbps(sizing.Mbps(vm.WritePeakBps)), hist, delta, cut})
		}
	}
	if len(rows) == 0 {
		return
	}
	d.table([]col{{d.T("col.name"), 17, 'L'}, {d.T("m.col.method"), 10, 'L'}, {d.T("m.col.copy"), 11, 'R'}, {d.T("m.col.first"), 11, 'R'}, {d.T("m.col.wavg"), 11, 'R'}, {d.T("m.col.wpeak"), 11, 'R'}, {d.T("m.col.history"), 9, 'R'}, {d.T("m.col.delta"), 11, 'R'}, {d.T("m.col.cutover"), 11, 'R'}}, rows, tableOpts{size: 7.4})
	d.para(d.T("m.sync.note"), 8, body, cMuted)
	if usage > 0 {
		d.gap(1)
		d.para(d.F("m.sync.usage", usage), 8, body, cWarn)
	}
	if noStats > 0 {
		d.gap(1)
		d.para(d.F("m.sync.no_stats", noStats), 8, body, cWarn)
	}
}

func (d *w) minutes(m float64) string {
	if m < 1 {
		return d.T("m.under_minute")
	}
	if m >= 90 {
		return d.duration(m / 60)
	}
	return d.F("m.mins", int(m+0.5))
}

func (d *w) migTarget(r *model.MigReport, fit sizing.Fit, tc *model.Cluster, t vmware.Totals) {
	d.section(7, d.T("m.sec.target"))
	if tc == nil {
		d.para(d.T("m.target.none"), 9, body, cInk)
		return
	}
	d.para(d.F("m.target.intro", tc.Label, tc.Version), 8.8, body, cInk)
	d.gap(1.5)
	var rows [][]string
	var status []string
	for _, c := range fit.Checks {
		need, have := "", ""
		switch c.Key {
		case "ram":
			need, have = fmtGiB(c.Need), fmtGiB(c.Have)
		case "cpu":
			need, have = fmtInt(int(c.Need))+" vCPU", d.F("m.cpu_have", int(c.Have/4), int(c.Have))
		case "storage":
			need, have = fmtBytes(c.Need), fmtBytes(c.Have)
			if len(c.Missing) > 0 {
				have += " · " + c.Missing[0]
			}
		case "placement":
			need = strings.Join(c.Missing, ", ")
			if need == "" {
				need = d.T("m.place_all")
			}
		case "networks":
			need, have = fmtInt(int(c.Need)), fmtInt(int(c.Have))
		}
		rows = append(rows, []string{d.T("m.chk." + c.Key), need, have, d.T("fit." + c.Status)})
		status = append(status, c.Status)
	}
	d.table([]col{{d.T("m.col.check"), 22, 'L'}, {d.T("m.col.need"), 34, 'L'}, {d.T("m.col.have"), 30, 'L'}, {d.T("col.status"), 14, 'L'}}, rows, tableOpts{style: func(row, c int) (cellStyle, bool) {
		if c == 3 {
			return cellStyle{st: strong, color: statusRGB(status[row])}, true
		}
		return cellStyle{}, false
	}})
	d.sub(d.T("m.target.storages"))
	rows = nil
	for _, s := range vmware.DiskStorages(tc) {
		rows = append(rows, []string{s.Name, s.Type, yesNo(d, s.Shared), fmtBytes(float64(s.Total)), fmtBytes(float64(s.Total - min(s.Used, s.Total)))})
	}
	d.table([]col{{d.T("col.storage"), 28, 'L'}, {d.T("col.stype"), 14, 'L'}, {d.T("col.shared"), 10, 'L'}, {d.T("col.capacity"), 14, 'R'}, {d.T("m.col.free"), 14, 'R'}}, rows, tableOpts{})
	d.sub(d.T("m.target.networks"))
	var bridges []string
	seen := map[string]bool{}
	for _, n := range tc.Nodes {
		for _, b := range n.Bridges {
			if !seen[b.Name] {
				seen[b.Name] = true
				vl := ""
				if b.VLANAware {
					vl = " (VLAN)"
				}
				bridges = append(bridges, b.Name+vl)
			}
		}
	}
	sort.Strings(bridges)
	d.kv([][2]string{{d.T("m.target.src_nets"), nz(d, strings.Join(t.Networks, ", "))}, {d.T("m.target.bridges"), nz(d, strings.Join(bridges, ", "))}})
	d.para(d.T("m.target.net_note"), 8, body, cMuted)
}

// migReadPath says where the Migrator appliance goes and how it reads disks.
func (d *w) migReadPath(r *model.MigReport) {
	d.section(8, d.T("m.sec.path"))
	d.para(d.T("m.path.intro"), 8.8, body, cInk)
	d.gap(1.5)
	var rows [][]string
	for si := range r.Sources {
		vc := &r.Sources[si]
		local := vmware.LocalDatastores(vc)
		type agg struct {
			vms, hot, nbd int
			ds            map[string]bool
			vsan          bool
		}
		by := map[string]*agg{}
		var order []string
		for _, vm := range vc.VMs {
			if !vm.Include || vm.Plan.Method == vmware.Blocked {
				continue
			}
			k := vm.Cluster
			if k == "" {
				k = vm.Host
			}
			a := by[k]
			if a == nil {
				a = &agg{ds: map[string]bool{}}
				by[k] = a
				order = append(order, k)
			}
			a.vms++
			if vm.Plan.ReadPath == "hotadd" {
				a.hot++
			} else {
				a.nbd++
			}
			if vm.Plan.VSAN {
				a.vsan = true
			}
			for _, dk := range vm.Disks {
				name := dk.Datastore
				if local[name] {
					name += " *"
				}
				a.ds[name] = true
			}
		}
		sort.Strings(order)
		for _, k := range order {
			a := by[k]
			where := d.T("m.path.proxy_cluster")
			if a.vsan {
				where = d.T("m.path.proxy_vsan")
			}
			rows = append(rows, []string{vc.Label, k, strconv.Itoa(a.vms), where, setStr(a.ds), fmt.Sprintf("%d / %d", a.hot, a.nbd)})
		}
	}
	if len(rows) > 0 {
		d.table([]col{{d.T("m.col.vcenter"), 13, 'L'}, {d.T("col.cluster"), 14, 'L'}, {d.T("m.col.vms"), 6, 'R'}, {d.T("m.col.proxy"), 28, 'L'}, {d.T("m.col.must_see"), 26, 'L'}, {d.T("m.col.hot_nbd"), 13, 'R'}}, rows, tableOpts{size: 7.6})
	}
	d.para(d.T("m.path.note"), 8, body, cMuted)
}

func (d *w) migMethod(r *model.MigReport) {
	d.section(9, d.T("m.sec.method"))
	var days float64
	for _, vc := range r.Sources {
		if vc.StatsDays > days {
			days = vc.StatsDays
		}
	}
	d.para(d.T("m.method1"), 8.8, body, cInk)
	d.gap(1.2)
	d.para(d.F("m.method2", round1(days)), 8.8, body, cInk)
	d.gap(1.2)
	d.para(d.T("m.method3"), 8.8, body, cInk)
	for _, vc := range r.Sources {
		for _, wn := range vc.Warnings {
			d.gap(1)
			d.para(vc.Label+": "+wn, 8, body, cWarn)
		}
	}
}

func (d *w) migNext() {
	d.section(10, d.T("p.sec.next"))
	d.para(d.T("m.p.next1"), 9.4, body, cInk)
	d.gap(1.5)
	d.para(d.F("m.p.next2", MigDataFile, MigVMsFile), 9, body, cMuted)
	d.gap(6)
	d.ensure(14)
	d.pdf.ImageOptions("logo-black.png", d.left, d.y, 30, 0, false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "")
	d.color(cMuted)
	d.draw(d.left+34, d.y+5.2, "kvmdr.ai  ·  sales@kvmdr.ai", 8.6, strong)
}
