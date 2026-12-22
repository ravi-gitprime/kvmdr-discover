package model

import "time"

// MigReport is what Discover for Migrator writes: one or more vCenters read
// through a read only user, the target Proxmox VE clusters, and the plan.
type MigReport struct {
	Tool        string      `json:"tool"`
	Version     string      `json:"version"`
	GeneratedAt time.Time   `json:"generated_at"`
	Language    string      `json:"language"`
	Anonymised  bool        `json:"anonymised"`
	Sources     []VCenter   `json:"sources"`
	Targets     []Cluster   `json:"targets"`
	Settings    MigSettings `json:"settings"`
}

// MigSettings are the few things the user tells Discover for Migrator.
type MigSettings struct {
	Company     string  `json:"company,omitempty"`
	LinkMbps    float64 `json:"link_mbps"`      // usable bandwidth from vCenter site to the Proxmox site
	SyncMinutes int     `json:"sync_minutes"`   // warm migration: minutes between delta syncs
	TargetID    string  `json:"target_id"`      // the target cluster the fit is checked on
	TargetStore string  `json:"target_storage"` // storage on the target the disks go to
}

// VCenter is one vCenter Server (or a single ESXi host) as read.
type VCenter struct {
	ID          string      `json:"id"`
	Label       string      `json:"label"`
	Name        string      `json:"name"`    // the server's own name (about.fullName)
	Version     string      `json:"version"` // e.g. 8.0.3
	Build       string      `json:"build"`
	APIType     string      `json:"api_type"` // VirtualCenter or HostAgent
	CollectedAt time.Time   `json:"collected_at"`
	Clusters    []VCluster  `json:"clusters"`
	Hosts       []ESXHost   `json:"hosts"`
	Datastores  []Datastore `json:"datastores"`
	VMs         []VM        `json:"vms"`
	StatsDays   float64     `json:"stats_days"` // the longest write history read
	Warnings    []string    `json:"warnings,omitempty"`
}

// VCluster is a vSphere cluster (or a host with no cluster).
type VCluster struct {
	Name  string `json:"name"`
	Hosts int    `json:"hosts"`
	VSAN  bool   `json:"vsan"`
	DRS   bool   `json:"drs"`
	HA    bool   `json:"ha"`
}

// ESXHost is one ESXi host.
type ESXHost struct {
	Name        string `json:"name"`
	Cluster     string `json:"cluster,omitempty"`
	Version     string `json:"version"`
	Build       string `json:"build"`
	CPUModel    string `json:"cpu_model,omitempty"`
	Threads     int    `json:"threads"`
	MemBytes    uint64 `json:"mem_bytes"`
	Connected   bool   `json:"connected"`
	Maintenance bool   `json:"maintenance,omitempty"`
}

// Datastore is one datastore.
type Datastore struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"` // VMFS, NFS, NFS41, vsan, VVOL, PMEM
	Capacity uint64   `json:"capacity"`
	Free     uint64   `json:"free"`
	Hosts    []string `json:"hosts,omitempty"`
}

// VM is one virtual machine with everything a migration needs to know.
type VM struct {
	ID          string   `json:"id"`   // managed object ID, e.g. vm-42
	UUID        string   `json:"uuid"` // instance UUID
	Name        string   `json:"name"`
	Cluster     string   `json:"cluster,omitempty"`
	Host        string   `json:"host,omitempty"`
	Template    bool     `json:"template,omitempty"`
	PowerState  string   `json:"power_state"` // poweredOn, poweredOff, suspended
	GuestID     string   `json:"guest_id"`
	GuestName   string   `json:"guest_name"` // configured OS, or what Tools reports
	OSFamily    string   `json:"os_family"`  // windows, linux, other
	HWVersion   string   `json:"hw_version"` // vmx-19
	Firmware    string   `json:"firmware"`   // bios or efi
	SecureBoot  bool     `json:"secure_boot,omitempty"`
	VTPM        bool     `json:"vtpm,omitempty"`
	Encrypted   bool     `json:"encrypted,omitempty"`
	FT          bool     `json:"ft,omitempty"`
	CBT         bool     `json:"cbt"`
	VCPUs       int      `json:"vcpus"`
	MemBytes    uint64   `json:"mem_bytes"`
	Tools       string   `json:"tools"` // running, not_running, not_installed
	ToolsVer    string   `json:"tools_version,omitempty"`
	Hostname    string   `json:"hostname,omitempty"`
	IPs         []string `json:"ips,omitempty"`
	Snapshots   int      `json:"snapshots"`
	Disks       []Disk   `json:"disks"`
	NICs        []VNIC   `json:"nics"`
	Passthrough []string `json:"passthrough,omitempty"` // PCI, USB or serial devices tied to the host
	ISO         bool     `json:"iso,omitempty"`         // a CD drive with an ISO attached

	ProvisionedBytes uint64  `json:"provisioned_bytes"`
	UsedBytes        uint64  `json:"used_bytes"`       // allocated on the datastores (committed, without snapshots where known)
	GuestUsedBytes   uint64  `json:"guest_used_bytes"` // used inside the guest, from VMware Tools
	WriteAvgBps      float64 `json:"write_avg_bps"`
	WritePeakBps     float64 `json:"write_peak_bps"`
	HistoryDays      float64 `json:"history_days"`
	RateSource       string  `json:"rate_source,omitempty"` // write, usage (reads and writes, an upper bound) or write_hour

	Include bool    `json:"include"`
	Plan    MigPlan `json:"plan"`
}

// Disk is one virtual disk.
type Disk struct {
	Label        string `json:"label"`
	Datastore    string `json:"datastore"`
	DSType       string `json:"datastore_type"`
	Capacity     uint64 `json:"capacity"`
	Used         uint64 `json:"used"`         // allocated on the datastore, 0 if not known
	Provisioning string `json:"provisioning"` // thin, lazy_zeroed, eager_zeroed, rdm_virtual, rdm_physical, other
	Mode         string `json:"mode"`         // persistent, independent_persistent, independent_nonpersistent
	Sharing      string `json:"sharing,omitempty"`
	Controller   string `json:"controller"` // pvscsi, lsilogic, lsisas, buslogic, nvme, sata, ide
	Backing      string `json:"backing"`    // flat, sesparse, rdm, other
}

// VNIC is one network adapter.
type VNIC struct {
	Label     string `json:"label"`
	Type      string `json:"type"` // vmxnet3, e1000e, e1000, vmxnet2, pcnet32, sriov
	Network   string `json:"network"`
	MAC       string `json:"mac"`
	Connected bool   `json:"connected"`
}

// MigPlan is Discover's view of how one VM can move.
type MigPlan struct {
	Method      string   `json:"method"`    // warm, cold, blocked
	ReadPath    string   `json:"read_path"` // hotadd, nbdssl
	Thin        bool     `json:"thin"`      // keep thin on the target
	VSAN        bool     `json:"vsan,omitempty"`
	CopyBytes   uint64   `json:"copy_bytes"`         // what the first full copy reads
	TargetBytes uint64   `json:"target_bytes"`       // what the disks take on the target
	Drivers     string   `json:"drivers"`            // virtio_win (install virtio-win before the move), virtio_inbox, manual
	TargetBus   string   `json:"target_bus"`         // virtio_scsi or sata
	TargetNIC   string   `json:"target_nic"`         // virtio or e1000e
	FirstHours  float64  `json:"first_hours"`        // first full copy at the link speed
	DeltaBytes  float64  `json:"delta_bytes"`        // written per sync interval at the average rate
	DeltaPeak   float64  `json:"delta_peak"`         // written per sync interval at the peak rate
	CutoverMin  float64  `json:"cutover_min"`        // final delta copy at the peak rate, in minutes, conversion not included
	Blockers    []string `json:"blockers,omitempty"` // i18n keys
	Notes       []string `json:"notes,omitempty"`    // i18n keys
}
