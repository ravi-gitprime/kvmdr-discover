// Package model holds everything KVMDR Discover collects and asks. It never holds
// API token secrets: those live only in the collector's memory while it runs.
package model

import "time"

// Report is the full set of data behind one PDF. It is also the JSON attached to it.
type Report struct {
	Tool        string    `json:"tool"`
	Version     string    `json:"version"`
	GeneratedAt time.Time `json:"generated_at"`
	Language    string    `json:"language"`
	Anonymised  bool      `json:"anonymised"`
	Clusters    []Cluster `json:"clusters"`
	Answers     Answers   `json:"answers"`
	DRTarget    DRTarget  `json:"dr_target"`
	SizingBasis string    `json:"sizing_basis"` // "used" or "provisioned"
}

// Role says what a cluster is to the customer.
const (
	RoleProduction = "production"
	RoleDR         = "dr"
)

type Cluster struct {
	ID          string       `json:"id"`
	Label       string       `json:"label"`
	Role        string       `json:"role"`
	Name        string       `json:"name"` // Proxmox cluster name, or the node name for a standalone host
	Version     string       `json:"version"`
	Quorate     *bool        `json:"quorate,omitempty"`
	Standalone  bool         `json:"standalone,omitempty"` // a single host with no cluster set up
	CollectedAt time.Time    `json:"collected_at"`
	Nodes       []Node       `json:"nodes"`
	Storages    []Storage    `json:"storages"`
	Guests      []Guest      `json:"guests"`
	BackupJobs  []BackupJob  `json:"backup_jobs"`
	Replication []ReplJob    `json:"replication_jobs"`
	HA          []HAResource `json:"ha_resources"`
	HARules     []HARule     `json:"ha_rules,omitempty"`
	Ceph        *Ceph        `json:"ceph,omitempty"`
	// WritePeakSeries is the sum of every guest's 30 minute peak write rate, per bucket
	// (bytes per second), used for the cluster wide peak.
	WritePeakSeries []Point  `json:"write_peak_series,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
	TokenPrivileges []string `json:"token_privileges,omitempty"`
}

type Point struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

type Node struct {
	Name     string   `json:"name"`
	Online   bool     `json:"online"`
	Threads  int      `json:"threads"`
	Sockets  int      `json:"sockets,omitempty"`
	Cores    int      `json:"cores,omitempty"`
	CPUModel string   `json:"cpu_model,omitempty"`
	MemTotal uint64   `json:"mem_total"`
	MemUsed  uint64   `json:"mem_used"`
	Bridges  []Bridge `json:"bridges,omitempty"`
}

type Bridge struct {
	Name      string `json:"name"`
	VLANAware bool   `json:"vlan_aware"`
}

type Storage struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Shared  bool     `json:"shared"`
	Content string   `json:"content,omitempty"`
	Nodes   []string `json:"nodes"`
	Total   uint64   `json:"total"`
	Used    uint64   `json:"used"`
	// Provisioned is the sum of guest volume sizes found on this storage.
	Provisioned uint64 `json:"provisioned"`
}

type Guest struct {
	ID       string   `json:"id"` // qemu/100, lxc/101
	VMID     int      `json:"vmid"`
	Type     string   `json:"type"` // qemu or lxc
	Name     string   `json:"name"`
	Node     string   `json:"node"`
	Status   string   `json:"status"`
	Template bool     `json:"template,omitempty"`
	Pool     string   `json:"pool,omitempty"`
	Tags     string   `json:"tags,omitempty"`
	OSType   string   `json:"ostype,omitempty"`
	VCPUs    int      `json:"vcpus"`
	MemBytes uint64   `json:"mem_bytes"`
	Volumes  []Volume `json:"volumes"`
	Networks []string `json:"networks,omitempty"` // bridge or bridge.vlan
	NICs     []NIC    `json:"nics,omitempty"`
	HAState  string   `json:"ha_state,omitempty"`
	HARules  []string `json:"ha_rules,omitempty"` // HA rules (Proxmox VE 9) or HA group (VE 8) naming this guest
	Created  int64    `json:"created,omitempty"`  // creation time from the config, Unix seconds

	// VMs only.
	BootBus string `json:"boot_bus,omitempty"` // virtio, vscsi, scsi, sata or ide
	Agent   string `json:"agent,omitempty"`    // installed, not_answering, not_enabled, stopped, not_checked
	OSName  string `json:"os_name,omitempty"`  // as the guest agent reports it
	Windows bool   `json:"windows,omitempty"`
	VirtIO  string `json:"virtio,omitempty"` // Windows VMs: yes, missing or unknown

	ProvisionedBytes uint64  `json:"provisioned_bytes"`
	UsedBytesEst     uint64  `json:"used_bytes_est"`
	UsedSource       string  `json:"used_source,omitempty"` // container, guest, thick or estimate
	WriteAvgBps      float64 `json:"write_avg_bps"`
	WritePeakBps     float64 `json:"write_peak_bps"`
	HistoryDays      float64 `json:"history_days"`

	Flags []string `json:"flags,omitempty"`

	// What the customer chose on the Guests page.
	Protect bool   `json:"protect"`
	Tier    int    `json:"tier"`
	Group   string `json:"group,omitempty"`
}

// DailyWriteBytes is the average bytes written per day over the history read.
func (g Guest) DailyWriteBytes() float64 { return g.WriteAvgBps * 86400 }

// UsedIsEstimate is true when the used figure is worked out from how full the storage is.
func (g Guest) UsedIsEstimate() bool { return g.UsedSource == "" || g.UsedSource == "estimate" }

// NIC is one network card. The MAC address stays out of the attached data.
type NIC struct {
	Key     string `json:"key"`             // net0
	Model   string `json:"model,omitempty"` // virtio, e1000, rtl8139, vmxnet3; veth for containers
	MAC     string `json:"-"`
	Bridge  string `json:"bridge"`
	VLAN    string `json:"vlan,omitempty"`
	Address bool   `json:"has_address,omitempty"` // the guest agent reports an address on it
}

type Volume struct {
	Key         string `json:"key"` // scsi0, virtio1, rootfs, mp0
	Storage     string `json:"storage,omitempty"`
	StorageType string `json:"storage_type,omitempty"`
	SizeBytes   uint64 `json:"size_bytes"`
	BindMount   bool   `json:"bind_mount,omitempty"`
}

type BackupJob struct {
	ID        string `json:"id"`
	Enabled   bool   `json:"enabled"`
	Schedule  string `json:"schedule"`
	Storage   string `json:"storage"`
	Selection string `json:"selection"` // all, list of VMIDs or pool
	Mode      string `json:"mode,omitempty"`
}

type ReplJob struct {
	ID       string `json:"id"`
	Guest    int    `json:"guest"`
	Target   string `json:"target"`
	Schedule string `json:"schedule"`
	Disabled bool   `json:"disabled,omitempty"`
}

type HAResource struct {
	SID   string `json:"sid"`
	State string `json:"state"`
	Group string `json:"group,omitempty"`
}

// HARule is an HA rule (Proxmox VE 9) or an HA group (Proxmox VE 8, kind "group").
type HARule struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"` // node-affinity, resource-affinity or group
	Resources []string `json:"resources,omitempty"`
	Nodes     []string `json:"nodes,omitempty"`
	Strict    bool     `json:"strict,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
}

type Ceph struct {
	Health     string     `json:"health"`
	OSDs       int        `json:"osds"`
	OSDsUp     int        `json:"osds_up"`
	BytesUsed  uint64     `json:"bytes_used"`
	BytesTotal uint64     `json:"bytes_total"`
	Pools      []CephPool `json:"pools,omitempty"`
}

type CephPool struct {
	Name      string  `json:"name"`
	Size      int     `json:"size"`
	MinSize   int     `json:"min_size"`
	BytesUsed uint64  `json:"bytes_used"`
	PctUsed   float64 `json:"pct_used"`
}

// Answers are the questions only the customer can answer.
type Answers struct {
	Company        string   `json:"company"`
	Contact        string   `json:"contact"`
	Email          string   `json:"email"`
	Phone          string   `json:"phone,omitempty"`
	Country        string   `json:"country,omitempty"`
	DRSite         string   `json:"dr_site"` // existing, planned, none
	LinkMbps       float64  `json:"link_mbps,omitempty"`
	DistanceKm     float64  `json:"distance_km,omitempty"`
	RTOTier1       string   `json:"rto_tier1,omitempty"`
	RTOTier2       string   `json:"rto_tier2,omitempty"`
	RTOTier3       string   `json:"rto_tier3,omitempty"`
	ArchiveMonthly int      `json:"archive_monthly"`
	ArchiveYearly  int      `json:"archive_yearly"`
	Compliance     []string `json:"compliance,omitempty"`
	ReIP           string   `json:"reip,omitempty"` // yes, no, unsure
	SimFrequency   string   `json:"simulation_frequency,omitempty"`
	CurrentTools   []string `json:"current_tools,omitempty"`
	OtherTools     string   `json:"other_tools,omitempty"`
	// RepoState says whether the repository exists now (a storage Discover read) or is
	// planned, or not attached to Proxmox (typed in).
	RepoState string `json:"repository_state,omitempty"` // exists, planned
	// RepoStorage is the storage chosen when it exists now: cluster ID / storage name.
	RepoStorage string  `json:"repository_storage,omitempty"`
	Repository  string  `json:"repository,omitempty"` // planned: nfs, iscsi, fc, unsure
	RepoFreeTB  float64 `json:"repository_free_tb,omitempty"`
	Notes       string  `json:"notes,omitempty"`
}

// DRTarget says where recovered guests would run.
type DRTarget struct {
	Mode  string   `json:"mode"`            // cluster, nodes, none
	Nodes []string `json:"nodes,omitempty"` // for mode nodes: production nodes used as the DR target
}
