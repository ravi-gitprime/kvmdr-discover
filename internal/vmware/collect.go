package vmware

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vmware/govmomi/performance"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

// Progress of a read, for the page.
type Progress struct {
	mu      sync.Mutex
	Running bool
	Stage   string // i18n key
	Done    int
	Total   int
	Started time.Time
	Ended   time.Time
}

func (p *Progress) set(stage string, done, total int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.Stage, p.Done, p.Total = stage, done, total
	p.mu.Unlock()
}

// Snapshot copies the progress.
func (p *Progress) Snapshot() Progress {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Progress{Running: p.Running, Stage: p.Stage, Done: p.Done, Total: p.Total, Started: p.Started, Ended: p.Ended}
}

// HistoryDays is how far back write rates are read.
const HistoryDays = 30

var vmProps = []string{"name", "config", "runtime.powerState", "runtime.host", "guest", "snapshot", "layoutEx", "summary.storage", "resourceConfig"}

// Collect reads the whole inventory into vc.
func Collect(ctx context.Context, c *Conn, vc *model.VCenter, prog *Progress) error {
	about := c.VC.ServiceContent.About
	vc.Name, vc.Version, vc.Build, vc.APIType = about.FullName, about.Version, about.Build, about.ApiType
	vc.CollectedAt = time.Now().UTC()

	m := view.NewManager(c.VC)
	root := c.VC.ServiceContent.RootFolder

	prog.set("mprog.hosts", 0, 0)
	var clusters []mo.ClusterComputeResource
	if err := retrieve(ctx, m, root, "ClusterComputeResource", []string{"name", "host", "configurationEx"}, &clusters); err != nil {
		return err
	}
	var hosts []mo.HostSystem
	if err := retrieve(ctx, m, root, "HostSystem", []string{"name", "summary.hardware", "summary.config.product", "runtime.connectionState", "runtime.inMaintenanceMode", "parent"}, &hosts); err != nil {
		return err
	}
	hostCluster := map[types.ManagedObjectReference]string{}
	for _, cl := range clusters {
		vcl := model.VCluster{Name: cl.Name, Hosts: len(cl.Host)}
		if ce, ok := cl.ConfigurationEx.(*types.ClusterConfigInfoEx); ok && ce != nil {
			if ce.VsanConfigInfo != nil && ce.VsanConfigInfo.Enabled != nil {
				vcl.VSAN = *ce.VsanConfigInfo.Enabled
			}
			if ce.DrsConfig.Enabled != nil {
				vcl.DRS = *ce.DrsConfig.Enabled
			}
			if ce.DasConfig.Enabled != nil {
				vcl.HA = *ce.DasConfig.Enabled
			}
		}
		vc.Clusters = append(vc.Clusters, vcl)
		for _, h := range cl.Host {
			hostCluster[h] = cl.Name
		}
	}
	hostName := map[types.ManagedObjectReference]string{}
	for _, h := range hosts {
		hostName[h.Self] = h.Name
		eh := model.ESXHost{Name: h.Name, Cluster: hostCluster[h.Self], Connected: h.Runtime.ConnectionState == types.HostSystemConnectionStateConnected, Maintenance: h.Runtime.InMaintenanceMode}
		if hw := h.Summary.Hardware; hw != nil {
			eh.CPUModel, eh.Threads, eh.MemBytes = strings.Join(strings.Fields(hw.CpuModel), " "), int(hw.NumCpuThreads), uint64(hw.MemorySize)
		}
		eh.Version, eh.Build = h.Summary.Config.Product.Version, h.Summary.Config.Product.Build
		vc.Hosts = append(vc.Hosts, eh)
	}
	sort.Slice(vc.Hosts, func(i, j int) bool { return vc.Hosts[i].Name < vc.Hosts[j].Name })

	prog.set("mprog.datastores", 0, 0)
	var dss []mo.Datastore
	if err := retrieve(ctx, m, root, "Datastore", []string{"summary", "host"}, &dss); err != nil {
		return err
	}
	dsType := map[types.ManagedObjectReference]string{}
	dsName := map[types.ManagedObjectReference]string{}
	for _, d := range dss {
		x := model.Datastore{Name: d.Summary.Name, Type: d.Summary.Type, Capacity: uint64(d.Summary.Capacity), Free: uint64(d.Summary.FreeSpace)}
		for _, hm := range d.Host {
			if n := hostName[hm.Key]; n != "" {
				x.Hosts = append(x.Hosts, n)
			}
		}
		sort.Strings(x.Hosts)
		dsType[d.Self], dsName[d.Self] = d.Summary.Type, d.Summary.Name
		vc.Datastores = append(vc.Datastores, x)
	}
	sort.Slice(vc.Datastores, func(i, j int) bool { return vc.Datastores[i].Name < vc.Datastores[j].Name })
	dsByName := map[string]string{}
	for _, d := range vc.Datastores {
		dsByName[d.Name] = d.Type
	}

	prog.set("mprog.vms", 0, 0)
	var vms []mo.VirtualMachine
	if err := retrieve(ctx, m, root, "VirtualMachine", vmProps, &vms); err != nil {
		return err
	}
	refs := make([]types.ManagedObjectReference, 0, len(vms))
	for i := range vms {
		v := &vms[i]
		if v.Config == nil {
			continue // a VM that is being created or is inaccessible
		}
		x := vmFrom(v, hostName, hostCluster, dsByName)
		vc.VMs = append(vc.VMs, x)
		if !x.Template {
			refs = append(refs, v.Self)
		}
	}

	var pgs []mo.DistributedVirtualPortgroup
	if err := retrieve(ctx, m, root, "DistributedVirtualPortgroup", []string{"name", "key"}, &pgs); err == nil {
		pg := map[string]string{}
		for _, g := range pgs {
			pg["dvs:"+g.Key] = g.Name
		}
		for i := range vc.VMs {
			for j := range vc.VMs[i].NICs {
				if n, ok := pg[vc.VMs[i].NICs[j].Network]; ok {
					vc.VMs[i].NICs[j].Network = n
				}
			}
		}
	}

	prog.set("mprog.stats", 0, len(refs))
	rates, days, err := writeRates(ctx, c, refs, prog)
	if err != nil {
		vc.Warnings = append(vc.Warnings, "write statistics not read: "+clip(err.Error(), 160))
	}
	vc.StatsDays = days
	for i := range vc.VMs {
		if r, ok := rates[vc.VMs[i].ID]; ok {
			vc.VMs[i].WriteAvgBps, vc.VMs[i].WritePeakBps, vc.VMs[i].HistoryDays, vc.VMs[i].RateSource = r.avg, r.peak, r.days, r.source
		}
	}
	sort.Slice(vc.VMs, func(i, j int) bool { return strings.ToLower(vc.VMs[i].Name) < strings.ToLower(vc.VMs[j].Name) })
	return nil
}

func retrieve(ctx context.Context, m *view.Manager, root types.ManagedObjectReference, kind string, props []string, dst any) error {
	v, err := m.CreateContainerView(ctx, root, []string{kind}, true)
	if err != nil {
		return wrapNet(err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = v.Destroy(dctx)
	}()
	if err := v.Retrieve(ctx, []string{kind}, props, dst); err != nil {
		return fmt.Errorf("reading %s: %w", kind, wrapNet(err))
	}
	return nil
}

func vmFrom(v *mo.VirtualMachine, hostName map[types.ManagedObjectReference]string, hostCluster map[types.ManagedObjectReference]string, dsType map[string]string) model.VM {
	cfg := v.Config
	x := model.VM{
		ID: v.Self.Value, UUID: cfg.InstanceUuid, Name: v.Name, Template: cfg.Template,
		PowerState: string(v.Runtime.PowerState), GuestID: cfg.GuestId, GuestName: cfg.GuestFullName,
		HWVersion: cfg.Version, Firmware: cfg.Firmware,
		VCPUs: int(cfg.Hardware.NumCPU), MemBytes: uint64(cfg.Hardware.MemoryMB) << 20,
	}
	if cfg.ChangeTrackingEnabled != nil {
		x.CBT = *cfg.ChangeTrackingEnabled
	}
	if x.Firmware == "" {
		x.Firmware = "bios"
	}
	if cfg.BootOptions != nil && cfg.BootOptions.EfiSecureBootEnabled != nil {
		x.SecureBoot = *cfg.BootOptions.EfiSecureBootEnabled
	}
	if cfg.KeyId != nil {
		x.Encrypted = true
	}
	if cfg.FtInfo != nil {
		x.FT = true
	}
	if h := v.Runtime.Host; h != nil {
		x.Host, x.Cluster = hostName[*h], hostCluster[*h]
	}
	if g := v.Guest; g != nil {
		switch {
		case g.ToolsRunningStatus == string(types.VirtualMachineToolsRunningStatusGuestToolsRunning):
			x.Tools = "running"
		case g.ToolsVersionStatus2 == string(types.VirtualMachineToolsVersionStatusGuestToolsNotInstalled):
			x.Tools = "not_installed"
		default:
			x.Tools = "not_running"
		}
		x.ToolsVer, x.Hostname = g.ToolsVersion, g.HostName
		if g.GuestFullName != "" && x.Tools == "running" {
			x.GuestName = g.GuestFullName
		}
		seen := map[string]bool{}
		for _, n := range g.Net {
			for _, ip := range n.IpAddress {
				if !seen[ip] && !strings.HasPrefix(ip, "fe80:") {
					seen[ip] = true
					x.IPs = append(x.IPs, ip)
				}
			}
		}
		for _, d := range g.Disk {
			if d.Capacity > d.FreeSpace {
				x.GuestUsedBytes += uint64(d.Capacity - d.FreeSpace)
			}
		}
	} else {
		x.Tools = "not_installed"
	}
	x.OSFamily = osFamily(cfg.GuestId, x.GuestName)
	if v.Snapshot != nil {
		x.Snapshots = countSnaps(v.Snapshot.RootSnapshotList)
	}

	// Disk files by key, for the allocated size of each disk's base extent.
	fileSize := map[int32]int64{}
	diskFiles := map[int32][]int32{}
	if l := v.LayoutEx; l != nil {
		for _, f := range l.File {
			fileSize[f.Key] = f.Size
		}
		for _, d := range l.Disk {
			if len(d.Chain) > 0 {
				diskFiles[d.Key] = d.Chain[0].FileKey // the base disk, not snapshot deltas
			}
		}
	}

	ctrl := map[int32]string{}
	for _, dev := range cfg.Hardware.Device {
		if name := controllerName(dev); name != "" {
			ctrl[dev.GetVirtualDevice().Key] = name
		}
	}
	var usedKnown bool
	for _, dev := range cfg.Hardware.Device {
		vd := dev.GetVirtualDevice()
		label := ""
		if vd.DeviceInfo != nil {
			label = vd.DeviceInfo.GetDescription().Label
		}
		switch d := dev.(type) {
		case *types.VirtualDisk:
			dk := diskFrom(d, label, ctrl[vd.ControllerKey], dsType)
			if keys, ok := diskFiles[vd.Key]; ok {
				var sz int64
				for _, k := range keys {
					sz += fileSize[k]
				}
				if sz > 0 {
					dk.Used = uint64(sz)
					usedKnown = true
				}
			}
			x.ProvisionedBytes += dk.Capacity
			x.UsedBytes += dk.Used
			x.Disks = append(x.Disks, dk)
		case types.BaseVirtualEthernetCard:
			x.NICs = append(x.NICs, nicFrom(d, label))
		case *types.VirtualPCIPassthrough:
			x.Passthrough = append(x.Passthrough, "pci")
		case *types.VirtualUSB:
			x.Passthrough = append(x.Passthrough, "usb")
		case *types.VirtualSerialPort:
			if _, ok := d.Backing.(*types.VirtualSerialPortDeviceBackingInfo); ok {
				x.Passthrough = append(x.Passthrough, "serial")
			}
		case *types.VirtualTPM:
			x.VTPM = true
		case *types.VirtualCdrom:
			if _, ok := d.Backing.(*types.VirtualCdromIsoBackingInfo); ok && vd.Connectable != nil && vd.Connectable.Connected {
				x.ISO = true
			}
		}
	}
	if !usedKnown && v.Summary.Storage != nil {
		x.UsedBytes = uint64(v.Summary.Storage.Committed)
	}
	return x
}

func countSnaps(l []types.VirtualMachineSnapshotTree) int {
	n := 0
	for _, s := range l {
		n += 1 + countSnaps(s.ChildSnapshotList)
	}
	return n
}

func controllerName(dev types.BaseVirtualDevice) string {
	switch dev.(type) {
	case *types.ParaVirtualSCSIController:
		return "pvscsi"
	case *types.VirtualLsiLogicController:
		return "lsilogic"
	case *types.VirtualLsiLogicSASController:
		return "lsisas"
	case *types.VirtualBusLogicController:
		return "buslogic"
	case *types.VirtualNVMEController:
		return "nvme"
	case *types.VirtualAHCIController, *types.VirtualSATAController:
		return "sata"
	case *types.VirtualIDEController:
		return "ide"
	}
	return ""
}

func diskFrom(d *types.VirtualDisk, label, ctrl string, dsType map[string]string) model.Disk {
	dk := model.Disk{Label: label, Controller: ctrl, Capacity: uint64(d.CapacityInBytes), Provisioning: "other", Backing: "other", Mode: "persistent"}
	if dk.Capacity == 0 {
		dk.Capacity = uint64(d.CapacityInKB) << 10
	}
	if dk.Controller == "" {
		dk.Controller = "other"
	}
	setDS := func(file string, mode string) {
		dk.Datastore = dsOf(file)
		dk.DSType = dsType[dk.Datastore]
		if mode != "" {
			dk.Mode = mode
		}
	}
	switch b := d.Backing.(type) {
	case *types.VirtualDiskFlatVer2BackingInfo:
		dk.Backing = "flat"
		setDS(b.FileName, b.DiskMode)
		dk.Sharing = b.Sharing
		switch {
		case b.ThinProvisioned != nil && *b.ThinProvisioned:
			dk.Provisioning = "thin"
		case b.EagerlyScrub != nil && *b.EagerlyScrub:
			dk.Provisioning = "eager_zeroed"
		default:
			dk.Provisioning = "lazy_zeroed"
		}
	case *types.VirtualDiskSeSparseBackingInfo:
		dk.Backing, dk.Provisioning = "sesparse", "thin"
		setDS(b.FileName, b.DiskMode)
	case *types.VirtualDiskSparseVer2BackingInfo:
		dk.Backing, dk.Provisioning = "sparse", "thin"
		setDS(b.FileName, b.DiskMode)
	case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
		dk.Backing = "rdm"
		setDS(b.FileName, b.DiskMode)
		dk.Sharing = b.Sharing
		if b.CompatibilityMode == string(types.VirtualDiskCompatibilityModePhysicalMode) {
			dk.Provisioning = "rdm_physical"
		} else {
			dk.Provisioning = "rdm_virtual"
		}
	default:
		if fb, ok := d.Backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
			setDS(fb.GetVirtualDeviceFileBackingInfo().FileName, "")
		}
	}
	if dk.Sharing == string(types.VirtualDiskSharingSharingNone) {
		dk.Sharing = ""
	}
	return dk
}

// dsOf takes the datastore name from "[ds1] vm/vm.vmdk".
func dsOf(file string) string {
	if strings.HasPrefix(file, "[") {
		if i := strings.Index(file, "]"); i > 0 {
			return file[1:i]
		}
	}
	return ""
}

func nicFrom(d types.BaseVirtualEthernetCard, label string) model.VNIC {
	c := d.GetVirtualEthernetCard()
	n := model.VNIC{Label: label, MAC: c.MacAddress, Type: "other"}
	if c.Connectable != nil {
		n.Connected = c.Connectable.StartConnected || c.Connectable.Connected
	}
	switch d.(type) {
	case *types.VirtualVmxnet3:
		n.Type = "vmxnet3"
	case *types.VirtualE1000e:
		n.Type = "e1000e"
	case *types.VirtualE1000:
		n.Type = "e1000"
	case *types.VirtualVmxnet2:
		n.Type = "vmxnet2"
	case *types.VirtualPCNet32:
		n.Type = "pcnet32"
	case *types.VirtualSriovEthernetCard:
		n.Type = "sriov"
	}
	switch b := c.Backing.(type) {
	case *types.VirtualEthernetCardNetworkBackingInfo:
		n.Network = b.DeviceName
	case *types.VirtualEthernetCardDistributedVirtualPortBackingInfo:
		n.Network = "dvs:" + b.Port.PortgroupKey
	case *types.VirtualEthernetCardOpaqueNetworkBackingInfo:
		n.Network = "nsx:" + b.OpaqueNetworkId
	}
	return n
}

// osFamily sorts the configured guest OS into windows, linux or other.
func osFamily(guestID, name string) string {
	g := strings.ToLower(guestID)
	switch {
	case strings.HasPrefix(g, "win"):
		return "windows"
	case strings.Contains(g, "linux"), strings.HasPrefix(g, "rhel"), strings.HasPrefix(g, "centos"),
		strings.HasPrefix(g, "oracle"), strings.HasPrefix(g, "debian"), strings.HasPrefix(g, "ubuntu"),
		strings.HasPrefix(g, "sles"), strings.HasPrefix(g, "suse"), strings.HasPrefix(g, "opensuse"),
		strings.HasPrefix(g, "fedora"), strings.HasPrefix(g, "rocky"), strings.HasPrefix(g, "almalinux"),
		strings.HasPrefix(g, "amazonlinux"), strings.HasPrefix(g, "photon"), strings.HasPrefix(g, "asianux"),
		strings.HasPrefix(g, "mandrake"), strings.HasPrefix(g, "mandriva"), strings.HasPrefix(g, "turbolinux"),
		strings.HasPrefix(g, "redhat"), strings.HasPrefix(g, "coreos"), strings.HasPrefix(g, "crxpod"):
		return "linux"
	}
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "windows"):
		return "windows"
	case strings.Contains(n, "linux"):
		return "linux"
	}
	return "other"
}

type rate struct {
	avg, peak, days float64
	source          string
}

// Write rate sources, best first.
const (
	RateWrite     = "write"      // disk.write.average history (statistics level 2 or more)
	RateUsage     = "usage"      // disk.usage.average history: reads and writes, an upper bound
	RateWriteHour = "write_hour" // disk.write.average real time, the past hour only
)

// writeRates reads each VM's write rate from the longest history the server
// keeps. vCenter records disk.write.average in its history only at statistics
// level 2 or more; at the default level 1 it keeps disk.usage.average (reads and
// writes together), used then as an upper bound. Real time data, kept for an
// hour, comes last.
func writeRates(ctx context.Context, c *Conn, refs []types.ManagedObjectReference, prog *Progress) (map[string]rate, float64, error) {
	out := map[string]rate{}
	if len(refs) == 0 {
		return out, 0, nil
	}
	pm := performance.NewManager(c.VC)
	type try struct {
		counter, source string
		interval        int32
		back            time.Duration
	}
	hist := []struct {
		interval int32
		back     time.Duration
	}{{7200, HistoryDays * 24 * time.Hour}, {1800, 7 * 24 * time.Hour}, {300, 24 * time.Hour}}
	var tries []try
	for _, h := range hist {
		tries = append(tries, try{"disk.write.average", RateWrite, h.interval, h.back})
	}
	for _, h := range hist {
		tries = append(tries, try{"disk.usage.average", RateUsage, h.interval, h.back})
	}
	tries = append(tries, try{"disk.write.average", RateWriteHour, 20, time.Hour})

	var maxDays float64
	var lastErr error
	pending := refs
	now := time.Now()
	for _, t := range tries {
		if len(pending) == 0 {
			break
		}
		var missed []types.ManagedObjectReference
		for i := 0; i < len(pending); i += 50 {
			if err := ctx.Err(); err != nil {
				return out, maxDays, err
			}
			batch := pending[i:min(i+50, len(pending))]
			got, err := sample(ctx, pm, t.counter, t.interval, now.Add(-t.back), batch)
			if err != nil {
				lastErr = err
				missed = append(missed, batch...)
				continue
			}
			for _, r := range batch {
				x, ok := got[r.Value]
				if !ok {
					missed = append(missed, r)
					continue
				}
				x.source = t.source
				out[r.Value] = x
				if x.days > maxDays {
					maxDays = x.days
				}
			}
			prog.set("mprog.stats", len(out), len(refs))
		}
		pending = missed
	}
	if len(out) == 0 && lastErr != nil {
		return out, 0, lastErr
	}
	return out, maxDays, nil
}

// sample reads one counter (KBps, aggregate instance) for a batch of VMs.
func sample(ctx context.Context, pm *performance.Manager, counter string, interval int32, start time.Time, batch []types.ManagedObjectReference) (map[string]rate, error) {
	spec := types.PerfQuerySpec{IntervalId: interval, StartTime: &start, MetricId: []types.PerfMetricId{{Instance: ""}}}
	if interval == 20 {
		spec.StartTime = nil
		spec.MaxSample = 180
	}
	res, err := pm.SampleByName(ctx, spec, []string{counter}, batch)
	if err != nil {
		return nil, err
	}
	series, err := pm.ToMetricSeries(ctx, res)
	if err != nil {
		return nil, err
	}
	out := map[string]rate{}
	for _, em := range series {
		var sum, peak float64
		var n int
		for _, s := range em.Value {
			if s.Instance != "" {
				continue
			}
			for _, v := range s.Value {
				if v < 0 {
					continue
				}
				f := float64(v) * 1024 // KBps to bytes per second
				sum += f
				n++
				peak = max(peak, f)
			}
		}
		if n == 0 {
			continue
		}
		days := float64(n) * float64(interval) / 86400
		if len(em.SampleInfo) > 1 {
			span := em.SampleInfo[len(em.SampleInfo)-1].Timestamp.Sub(em.SampleInfo[0].Timestamp)
			days = (span.Seconds() + float64(interval)) / 86400
		}
		out[em.Entity.Value] = rate{avg: sum / float64(n), peak: peak, days: days}
	}
	return out, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
