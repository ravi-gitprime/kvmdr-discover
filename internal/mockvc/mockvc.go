// Package mockvc runs the govmomi vCenter simulator (vcsim) with VMs set up to
// cover every case Discover for Migrator reports: warm, cold, thin, thick,
// vSAN, CBT off, vTPM and Secure Boot, independent and RDM disks, templates.
package mockvc

import (
	"crypto/tls"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// The simulator's test user.
const (
	User     = "user"
	Password = "pass"
)

// Server is a running simulator.
type Server struct {
	m   *simulator.Model
	srv *simulator.Server
	URL *url.URL
}

// Close stops the simulator.
func (s *Server) Close() {
	s.srv.Close()
	s.m.Remove()
}

// Cert is the simulator's TLS certificate (DER).
func (s *Server) Cert() []byte { return s.srv.Certificate().Raw }

// Profile describes one VM in the simulated estate.
type Profile struct {
	Name      string
	GuestID   string
	GuestName string
	Power     types.VirtualMachinePowerState
	Firmware  string
	Secure    bool
	VTPM      bool
	CBT       bool
	Tools     bool
	CPUs      int32
	MemMB     int32
	Disks     []DiskSpec
	Snaps     int
	Template  bool
	VSAN      bool
	IPs       []string
	HW        string
}

// DiskSpec is one disk of a profile.
type DiskSpec struct {
	GB    int64
	Prov  string // thin, lazy, eager, rdmp, rdmv
	Mode  string // persistent or independent_persistent
	UsedP int    // percent allocated on the datastore
}

// Estate is the set of VMs the simulator is given.
var Estate = []Profile{
	{Name: "sql01", GuestID: "windows2019srv_64Guest", GuestName: "Microsoft Windows Server 2019 (64-bit)", Power: "poweredOn", Firmware: "efi", Secure: true, VTPM: true, CBT: true, Tools: true, CPUs: 8, MemMB: 32768,
		Disks: []DiskSpec{{GB: 100, Prov: "thin", UsedP: 45}, {GB: 500, Prov: "eager", UsedP: 100}}, Snaps: 1, IPs: []string{"10.10.1.21"}, HW: "vmx-19"},
	{Name: "web01", GuestID: "ubuntu64Guest", GuestName: "Ubuntu Linux (64-bit)", Power: "poweredOn", Firmware: "bios", CBT: false, Tools: true, CPUs: 2, MemMB: 4096,
		Disks: []DiskSpec{{GB: 40, Prov: "thin", UsedP: 30}}, IPs: []string{"10.10.1.31"}, HW: "vmx-15"},
	{Name: "app02", GuestID: "rhel8_64Guest", GuestName: "Red Hat Enterprise Linux 8 (64-bit)", Power: "poweredOn", Firmware: "efi", CBT: true, Tools: true, CPUs: 4, MemMB: 8192,
		Disks: []DiskSpec{{GB: 60, Prov: "thin", UsedP: 50}, {GB: 200, Prov: "lazy", Mode: "independent_persistent", UsedP: 100}}, IPs: []string{"10.10.1.41"}, HW: "vmx-17", VSAN: true},
	{Name: "vdi-gold", GuestID: "windows9_64Guest", GuestName: "Microsoft Windows 10 (64-bit)", Power: "poweredOff", Firmware: "efi", Secure: true, CBT: false, Tools: false, CPUs: 2, MemMB: 8192,
		Disks: []DiskSpec{{GB: 80, Prov: "thin", UsedP: 35}}, HW: "vmx-19", Template: true},
	{Name: "legacy-bsd", GuestID: "freebsd12_64Guest", GuestName: "FreeBSD 12 (64-bit)", Power: "poweredOff", Firmware: "bios", Tools: false, CPUs: 1, MemMB: 2048,
		Disks: []DiskSpec{{GB: 20, Prov: "lazy", UsedP: 100}}, HW: "vmx-13"},
	{Name: "oracle-rac1", GuestID: "oracleLinux8_64Guest", GuestName: "Oracle Linux 8 (64-bit)", Power: "poweredOn", Firmware: "bios", CBT: true, Tools: true, CPUs: 16, MemMB: 65536,
		Disks: []DiskSpec{{GB: 100, Prov: "thin", UsedP: 60}, {GB: 1024, Prov: "rdmp", UsedP: 100}}, IPs: []string{"10.10.2.11"}, HW: "vmx-19"},
	{Name: "file01", GuestID: "windows2022srvNext_64Guest", GuestName: "Microsoft Windows Server 2022 (64-bit)", Power: "poweredOn", Firmware: "efi", CBT: true, Tools: true, CPUs: 4, MemMB: 16384,
		Disks: []DiskSpec{{GB: 120, Prov: "thin", UsedP: 40}, {GB: 2048, Prov: "thin", UsedP: 55}}, IPs: []string{"10.10.1.51"}, HW: "vmx-20", VSAN: true, Snaps: 3},
	{Name: "dns02", GuestID: "debian12_64Guest", GuestName: "Debian GNU/Linux 12 (64-bit)", Power: "poweredOn", Firmware: "bios", CBT: true, Tools: false, CPUs: 1, MemMB: 1024,
		Disks: []DiskSpec{{GB: 16, Prov: "thin", UsedP: 25}}, HW: "vmx-19"},
}

// Start runs the simulator on addr ("127.0.0.1:0" for any free port).
func Start(addr string) (*Server, error) {
	m := simulator.VPX()
	m.Datacenter, m.Cluster, m.ClusterHost, m.Host, m.Machine = 1, 2, 3, 1, 3
	if err := m.Create(); err != nil {
		return nil, err
	}
	if err := shape(m); err != nil {
		m.Remove()
		return nil, err
	}
	m.Service.TLS = new(tls.Config)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	// an explicit user, so a wrong password is refused as a real vCenter would
	m.Service.Listen = &url.URL{Host: addr, User: url.UserPassword(User, Password)}
	srv := m.Service.NewServer()
	return &Server{m: m, srv: srv, URL: srv.URL}, nil
}

func shape(m *simulator.Model) error {
	reg := m.Map()
	var vms []*simulator.VirtualMachine
	for _, e := range reg.All("VirtualMachine") {
		vms = append(vms, e.(*simulator.VirtualMachine))
	}
	sort.Slice(vms, func(i, j int) bool { return vms[i].Name < vms[j].Name })
	if len(vms) < len(Estate) {
		return fmt.Errorf("simulator made %d VMs, %d needed", len(vms), len(Estate))
	}
	var dss []*simulator.Datastore
	for _, e := range reg.All("Datastore") {
		dss = append(dss, e.(*simulator.Datastore))
	}
	sort.Slice(dss, func(i, j int) bool { return dss[i].Name < dss[j].Name })
	if len(dss) == 0 {
		return fmt.Errorf("simulator has no datastore")
	}
	vmfs := dss[0]
	vmfs.Summary.Type = "VMFS"
	// a second, vSAN datastore record, so vSAN disks have a datastore to name
	vsanName := "vsanDatastore"
	for i, p := range Estate {
		vm := vms[i]
		apply(vm, p, vmfs.Name, vsanName)
	}
	for _, vm := range vms[len(Estate):] {
		vm.Config.Template = true // spare simulator VMs: templates, not counted by default
		vm.Runtime.PowerState = types.VirtualMachinePowerStatePoweredOff
		vm.Name = "spare-" + strings.ToLower(vm.Name)
		vm.Config.Name = vm.Name
	}
	// Add a vSAN datastore object by cloning the first one's record.
	// the first cluster runs vSAN, as a cluster holding vSAN VMs would
	var cls []*simulator.ClusterComputeResource
	for _, e := range reg.All("ClusterComputeResource") {
		cls = append(cls, e.(*simulator.ClusterComputeResource))
	}
	sort.Slice(cls, func(i, j int) bool { return cls[i].Name < cls[j].Name })
	if len(cls) > 0 {
		if ce, ok := cls[0].ConfigurationEx.(*types.ClusterConfigInfoEx); ok {
			ce.VsanConfigInfo = &types.VsanClusterConfigInfo{Enabled: types.NewBool(true)}
		}
	}
	vs := *vmfs
	vs.Self = types.ManagedObjectReference{Type: "Datastore", Value: "datastore-vsan"}
	vs.Name = vsanName
	vs.Summary.Name = vsanName
	vs.Summary.Type = "vsan"
	vs.Summary.Datastore = &vs.Self
	vs.Summary.Capacity = 40 << 40
	vs.Summary.FreeSpace = 22 << 40
	vs.Summary.Url = "ds:///vmfs/volumes/vsan:52a1/"
	reg.PutEntity(reg.Get(*vmfs.Parent).(mo.Entity), &vs)
	if f, ok := reg.Get(*vmfs.Parent).(*simulator.Folder); ok {
		f.ChildEntity = append(f.ChildEntity, vs.Self)
	}
	return nil
}

func apply(vm *simulator.VirtualMachine, p Profile, vmfs, vsan string) {
	vm.Name = p.Name
	c := vm.Config
	c.Name = p.Name
	c.GuestId, c.GuestFullName = p.GuestID, p.GuestName
	c.Firmware = p.Firmware
	c.Version = p.HW
	c.Hardware.NumCPU, c.Hardware.MemoryMB = p.CPUs, p.MemMB
	c.ChangeTrackingEnabled = types.NewBool(p.CBT)
	c.BootOptions = &types.VirtualMachineBootOptions{EfiSecureBootEnabled: types.NewBool(p.Secure)}
	c.Template = p.Template
	vm.Runtime.PowerState = p.Power
	vm.Summary.Runtime.PowerState = p.Power
	if p.Tools {
		vm.Guest.ToolsRunningStatus = string(types.VirtualMachineToolsRunningStatusGuestToolsRunning)
		vm.Guest.ToolsVersionStatus2 = string(types.VirtualMachineToolsVersionStatusGuestToolsCurrent)
		vm.Guest.ToolsVersion = "12352"
		vm.Guest.HostName = p.Name + ".corp.local"
		vm.Guest.GuestFullName = p.GuestName
		vm.Guest.Net = []types.GuestNicInfo{{IpAddress: p.IPs, Connected: true}}
	} else {
		vm.Guest.ToolsRunningStatus = string(types.VirtualMachineToolsRunningStatusGuestToolsNotRunning)
		vm.Guest.ToolsVersionStatus2 = string(types.VirtualMachineToolsVersionStatusGuestToolsNotInstalled)
		vm.Guest.Net = nil
		vm.Guest.IpAddress = ""
	}

	// Replace the disks with the profile's disks, keeping the first controller.
	var keep []types.BaseVirtualDevice
	var ctrlKey int32 = 1000
	var nextKey int32 = 2000
	var guestDisks []types.GuestDiskInfo
	for _, d := range c.Hardware.Device {
		if _, ok := d.(*types.VirtualDisk); ok {
			continue
		}
		if sc, ok := d.(types.BaseVirtualSCSIController); ok {
			ctrlKey = sc.GetVirtualSCSIController().Key
		}
		keep = append(keep, d)
	}
	var files []types.VirtualMachineFileLayoutExFileInfo
	var layoutDisks []types.VirtualMachineFileLayoutExDiskLayout
	for i, ds := range p.Disks {
		dsName := vmfs
		if p.VSAN {
			dsName = vsan
		}
		file := fmt.Sprintf("[%s] %s/%s_%d.vmdk", dsName, p.Name, p.Name, i)
		key := nextKey + int32(i)
		mode := ds.Mode
		if mode == "" {
			mode = "persistent"
		}
		disk := &types.VirtualDisk{CapacityInBytes: ds.GB << 30}
		disk.Key, disk.ControllerKey, disk.UnitNumber = key, ctrlKey, types.NewInt32(int32(i))
		disk.DeviceInfo = &types.Description{Label: fmt.Sprintf("Hard disk %d", i+1)}
		switch ds.Prov {
		case "rdmp", "rdmv":
			cm := types.VirtualDiskCompatibilityModePhysicalMode
			if ds.Prov == "rdmv" {
				cm = types.VirtualDiskCompatibilityModeVirtualMode
			}
			disk.Backing = &types.VirtualDiskRawDiskMappingVer1BackingInfo{
				VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{FileName: file},
				CompatibilityMode:            string(cm), DiskMode: mode, Sharing: string(types.VirtualDiskSharingSharingNone)}
		default:
			b := &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{FileName: file}, DiskMode: mode,
				ThinProvisioned: types.NewBool(ds.Prov == "thin"), EagerlyScrub: types.NewBool(ds.Prov == "eager"), Sharing: string(types.VirtualDiskSharingSharingNone)}
			disk.Backing = b
		}
		keep = append(keep, disk)
		used := ds.GB << 30 * int64(ds.UsedP) / 100
		files = append(files, types.VirtualMachineFileLayoutExFileInfo{Key: int32(100 + i), Name: file, Type: "diskExtent", Size: used})
		layoutDisks = append(layoutDisks, types.VirtualMachineFileLayoutExDiskLayout{Key: key, Chain: []types.VirtualMachineFileLayoutExDiskUnit{{FileKey: []int32{int32(100 + i)}}}})
		if p.Tools && ds.Prov != "rdmp" {
			guestDisks = append(guestDisks, types.GuestDiskInfo{DiskPath: fmt.Sprintf("/d%d", i), Capacity: ds.GB << 30, FreeSpace: (ds.GB << 30) * int64(100-ds.UsedP+10) / 100})
		}
	}
	if p.VTPM {
		t := &types.VirtualTPM{}
		t.Key = 11000
		keep = append(keep, t)
	}
	for _, d := range keep {
		if n, ok := d.(types.BaseVirtualEthernetCard); ok && p.Name == "legacy-bsd" {
			n.GetVirtualEthernetCard().MacAddress = "00:50:56:aa:00:13"
		}
	}
	c.Hardware.Device = keep
	vm.Guest.Disk = guestDisks
	vm.LayoutEx = &types.VirtualMachineFileLayoutEx{File: files, Disk: layoutDisks}
	if p.Snaps > 0 {
		var tree []types.VirtualMachineSnapshotTree
		for i := p.Snaps; i > 0; i-- {
			t := types.VirtualMachineSnapshotTree{Name: fmt.Sprintf("snap%d", i), ChildSnapshotList: tree}
			tree = []types.VirtualMachineSnapshotTree{t}
		}
		vm.Snapshot = &types.VirtualMachineSnapshotInfo{RootSnapshotList: tree}
	} else {
		vm.Snapshot = nil
	}
}
