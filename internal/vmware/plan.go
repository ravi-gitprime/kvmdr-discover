package vmware

import (
	"sort"
	"strconv"
	"strings"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
)

// Methods.
const (
	Warm    = "warm"
	Cold    = "cold"
	Blocked = "blocked"
)

// Defaults for the settings.
const (
	DefaultLinkMbps    = 1000
	DefaultSyncMinutes = 60
)

// PlanVM works out how one VM can move. localDS names datastores that only
// one host can see (a proxy there cannot reach them from another host).
func PlanVM(vm *model.VM, st model.MigSettings, localDS map[string]bool) model.MigPlan {
	link := st.LinkMbps
	if link <= 0 {
		link = DefaultLinkMbps
	}
	syncMin := st.SyncMinutes
	if syncMin <= 0 {
		syncMin = DefaultSyncMinutes
	}
	p := model.MigPlan{Thin: true, ReadPath: "hotadd"}
	block := func(k string) { p.Blockers = appendOnce(p.Blockers, k) }
	note := func(k string) { p.Notes = appendOnce(p.Notes, k) }
	cold := false

	switch {
	case vm.Template:
		cold = true
		note("n.template")
	case vm.PowerState == "poweredOff":
		cold = true
		note("n.powered_off")
	case vm.PowerState == "suspended":
		cold = true
		note("n.suspended")
	}
	if vm.FT {
		block("b.ft")
	}
	if vm.Encrypted {
		block("b.encrypted")
	}
	if hwVersion(vm.HWVersion) > 0 && hwVersion(vm.HWVersion) < 7 {
		cold = true
		note("n.hw_old")
	}
	for _, d := range vm.Disks {
		switch d.Provisioning {
		case "rdm_physical":
			block("b.rdm_physical")
		case "rdm_virtual":
			note("n.rdm_virtual")
		}
		if strings.Contains(d.Sharing, "MultiWriter") {
			block("b.multiwriter")
		}
		if strings.HasPrefix(d.Mode, "independent") {
			cold = true
			note("n.independent")
		}
		if strings.EqualFold(d.DSType, "vsan") {
			p.VSAN = true
		}
		if localDS[d.Datastore] {
			note("n.local_ds")
		}
		switch d.Provisioning {
		case "thin":
			used := d.Used
			if used == 0 || used > d.Capacity {
				used = d.Capacity
			}
			p.CopyBytes += used
			p.TargetBytes += used
		case "rdm_physical":
		default:
			p.CopyBytes += d.Capacity
			p.TargetBytes += d.Capacity
			if d.Provisioning == "lazy_zeroed" || d.Provisioning == "eager_zeroed" {
				note("n.thick")
			}
		}
	}
	if len(vm.Disks) == 0 {
		block("b.no_disks")
	}
	for _, x := range vm.Passthrough {
		switch x {
		case "pci":
			cold = true
			note("n.pci")
		case "usb", "serial":
			note("n.host_device")
		}
	}
	if p.VSAN {
		note("n.vsan")
	}
	if vm.Snapshots > 0 {
		note("n.snapshots")
	}
	if vm.ISO {
		note("n.iso")
	}
	if vm.VTPM {
		note("n.vtpm")
	}
	if vm.Firmware == "efi" && vm.SecureBoot {
		note("n.secureboot")
	}
	if vm.PowerState == "poweredOn" && vm.Tools != "running" {
		note("n.no_tools")
	}

	switch vm.OSFamily {
	case "windows":
		p.Drivers, p.TargetBus, p.TargetNIC = "virtio_inject", "virtio_scsi", "virtio"
		note("n.windows")
	case "linux":
		p.Drivers, p.TargetBus, p.TargetNIC = "virtio_inbox", "virtio_scsi", "virtio"
	default:
		p.Drivers, p.TargetBus, p.TargetNIC = "manual", "sata", "e1000"
		note("n.os_manual")
	}

	bps := link * 1e6 / 8
	p.FirstHours = float64(p.CopyBytes) / bps / 3600
	if !cold && len(p.Blockers) == 0 {
		if !vm.CBT {
			note("n.cbt_off")
		}
		if vm.HistoryDays <= 0 {
			note("n.no_stats")
		}
		sec := float64(syncMin) * 60
		p.DeltaBytes = vm.WriteAvgBps * sec
		p.DeltaPeak = vm.WritePeakBps * sec
		p.CutoverMin = p.DeltaPeak / bps / 60
		if vm.WriteAvgBps >= bps*0.8 {
			cold = true
			note("n.churn")
		}
	}
	switch {
	case len(p.Blockers) > 0:
		p.Method = Blocked
	case cold:
		p.Method = Cold
		p.DeltaBytes, p.DeltaPeak, p.CutoverMin = 0, 0, 0
	default:
		p.Method = Warm
	}
	for _, d := range vm.Disks {
		if localDS[d.Datastore] {
			p.ReadPath = "nbdssl"
		}
	}
	return p
}

// LocalDatastores names the datastores only one host sees.
func LocalDatastores(vc *model.VCenter) map[string]bool {
	m := map[string]bool{}
	for _, d := range vc.Datastores {
		if len(d.Hosts) == 1 {
			m[d.Name] = true
		}
	}
	return m
}

// PlanAll fills in the plan of every VM and returns how many of each method.
func PlanAll(r *model.MigReport) {
	for i := range r.Sources {
		vc := &r.Sources[i]
		local := LocalDatastores(vc)
		for j := range vc.VMs {
			vc.VMs[j].Plan = PlanVM(&vc.VMs[j], r.Settings, local)
		}
	}
}

// DefaultInclude is the starting tick: every VM that is not a template.
func DefaultInclude(vm *model.VM) bool { return !vm.Template }

// Totals over the included VMs.
type Totals struct {
	VMs, Warm, Cold, Blocked  int
	Windows, Linux, Other     int
	VCPUs                     int
	MemBytes                  float64
	Provisioned, Used, Target float64
	Copy                      float64
	FirstHours                float64
	WriteAvg, WritePeak       float64
	VSAN, NoCBT, Thick        int
	Networks                  []string
}

// Sum adds up the included VMs of every source.
func Sum(r *model.MigReport) Totals {
	var t Totals
	nets := map[string]bool{}
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if !vm.Include {
				continue
			}
			t.VMs++
			switch vm.Plan.Method {
			case Warm:
				t.Warm++
			case Cold:
				t.Cold++
			default:
				t.Blocked++
			}
			switch vm.OSFamily {
			case "windows":
				t.Windows++
			case "linux":
				t.Linux++
			default:
				t.Other++
			}
			t.VCPUs += vm.VCPUs
			t.MemBytes += float64(vm.MemBytes)
			t.Provisioned += float64(vm.ProvisionedBytes)
			t.Used += float64(vm.UsedBytes)
			t.Target += float64(vm.Plan.TargetBytes)
			t.Copy += float64(vm.Plan.CopyBytes)
			t.FirstHours += vm.Plan.FirstHours
			t.WriteAvg += vm.WriteAvgBps
			t.WritePeak += vm.WritePeakBps
			if vm.Plan.VSAN {
				t.VSAN++
			}
			if !vm.CBT && vm.Plan.Method == Warm {
				t.NoCBT++
			}
			for _, n := range vm.Plan.Notes {
				if n == "n.thick" {
					t.Thick++
				}
			}
			for _, n := range vm.NICs {
				if n.Network != "" {
					nets[n.Network] = true
				}
			}
		}
	}
	for n := range nets {
		t.Networks = append(t.Networks, n)
	}
	sort.Strings(t.Networks)
	return t
}

// TargetFit checks the chosen target cluster against the included VMs.
func TargetFit(r *model.MigReport) (sizing.Fit, *model.Cluster) {
	var tc *model.Cluster
	for i := range r.Targets {
		if r.Targets[i].ID == r.Settings.TargetID || tc == nil {
			tc = &r.Targets[i]
		}
	}
	f := sizing.Fit{Mode: "none"}
	if tc == nil {
		return f, nil
	}
	f.Mode = "cluster"
	t := Sum(r)
	var memFree, maxFree float64
	var threads, maxThreads int
	for _, n := range tc.Nodes {
		if !n.Online {
			continue
		}
		free := float64(n.MemTotal) - float64(n.MemUsed)
		if free < 0 {
			free = 0
		}
		memFree += free
		threads += n.Threads
		if free > maxFree {
			maxFree = free
		}
		if n.Threads > maxThreads {
			maxThreads = n.Threads
		}
		f.Nodes = append(f.Nodes, sizing.FitNode{Cluster: tc.Label, Name: n.Name, MemTotal: float64(n.MemTotal), MemFree: free, Threads: n.Threads})
	}
	f.Checks = append(f.Checks, sizing.Check{Key: "ram", Status: ratio(t.MemBytes, memFree), Need: t.MemBytes, Have: memFree})
	f.Checks = append(f.Checks, sizing.Check{Key: "cpu", Status: ratio(float64(t.VCPUs), float64(threads*4)), Need: float64(t.VCPUs), Have: float64(threads * 4)})

	place := sizing.Check{Key: "placement", Status: sizing.OK}
	for _, vc := range r.Sources {
		for _, vm := range vc.VMs {
			if vm.Include && (float64(vm.MemBytes) > maxFree || vm.VCPUs > maxThreads) {
				place.Missing = append(place.Missing, vm.Name)
			}
		}
	}
	place.Need = float64(len(place.Missing))
	if len(place.Missing) > 0 {
		place.Status = sizing.Fail
	}
	f.Checks = append(f.Checks, place)

	st := TargetStorage(tc, r.Settings.TargetStore)
	sc := sizing.Check{Key: "storage", Need: t.Target}
	if st != nil {
		have := float64(st.Total) - float64(st.Used)
		if have < 0 {
			have = 0
		}
		sc.Have = have
		sc.Status = ratio(t.Target, have)
		sc.Missing = []string{st.Name}
	} else {
		sc.Status = sizing.Unknown
	}
	f.Checks = append(f.Checks, sc)

	bridges := map[string]bool{}
	for _, n := range tc.Nodes {
		for _, b := range n.Bridges {
			bridges[b.Name] = true
		}
	}
	nc := sizing.Check{Key: "networks", Need: float64(len(t.Networks)), Have: float64(len(bridges)), Status: sizing.OK, Missing: t.Networks}
	if len(bridges) == 0 && len(t.Networks) > 0 {
		nc.Status = sizing.Fail
	}
	f.Checks = append(f.Checks, nc)
	return f, tc
}

// DiskStorages lists the target storages that can hold VM disks, largest free
// first. A local storage is listed once, with the sizes of all its nodes added up.
func DiskStorages(tc *model.Cluster) []model.Storage {
	var out []model.Storage
	at := map[string]int{}
	for _, s := range tc.Storages {
		if s.Content != "" && !strings.Contains(s.Content, "images") {
			continue
		}
		if i, ok := at[s.Name]; ok {
			if !s.Shared {
				out[i].Total += s.Total
				out[i].Used += s.Used
				out[i].Nodes = append(out[i].Nodes, s.Nodes...)
			}
			continue
		}
		s.Nodes = append([]string(nil), s.Nodes...)
		at[s.Name] = len(out)
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Total-min(out[i].Used, out[i].Total) > out[j].Total-min(out[j].Used, out[j].Total)
	})
	return out
}

// TargetStorage is the chosen storage, or the one with most free space.
func TargetStorage(tc *model.Cluster, name string) *model.Storage {
	list := DiskStorages(tc)
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	if len(list) > 0 {
		return &list[0]
	}
	return nil
}

func ratio(need, have float64) string {
	switch {
	case need <= 0:
		return sizing.OK
	case have <= 0:
		return sizing.Fail
	case need <= have*0.9:
		return sizing.OK
	case need <= have:
		return sizing.Warn
	}
	return sizing.Fail
}

func hwVersion(s string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(s, "vmx-"))
	return n
}

func appendOnce(xs []string, x string) []string {
	for _, v := range xs {
		if v == x {
			return xs
		}
	}
	return append(xs, x)
}
