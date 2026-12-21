package collect

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

var (
	vmDiskKey = regexp.MustCompile(`^(ide|sata|scsi|virtio)\d+$|^efidisk0$|^tpmstate0$`)
	ctVolKey  = regexp.MustCompile(`^(rootfs|mp\d+)$`)
	netKey    = regexp.MustCompile(`^net\d+$`)
	passKey   = regexp.MustCompile(`^(hostpci\d+|usb\d+|dev\d+)$`)
)

// parseSize reads Proxmox sizes such as 32G, 512M, 1.5T or a bare byte count.
func parseSize(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := float64(1)
	switch s[len(s)-1] {
	case 'K', 'k':
		mult = 1 << 10
	case 'M', 'm':
		mult = 1 << 20
	case 'G', 'g':
		mult = 1 << 30
	case 'T', 't':
		mult = 1 << 40
	}
	if mult != 1 {
		s = s[:len(s)-1]
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0
	}
	return uint64(f * mult)
}

// splitOpts splits "vol,key=val,flag" into the leading value and the options.
func splitOpts(v string) (string, map[string]string) {
	parts := strings.Split(v, ",")
	opts := make(map[string]string, len(parts))
	first := ""
	for i, p := range parts {
		if k, val, ok := strings.Cut(p, "="); ok {
			opts[strings.TrimSpace(k)] = strings.TrimSpace(val)
		} else if i == 0 {
			first = strings.TrimSpace(p)
		} else {
			opts[strings.TrimSpace(p)] = ""
		}
	}
	return first, opts
}

// guestConfig is the subset of a VM or container config Discover needs.
type guestConfig struct {
	Volumes      []model.Volume
	Networks     []string
	NICs         []model.NIC
	Passthrough  bool
	OSType       string
	Created      int64
	AgentEnabled bool
	BootBus      string
}

// nicModels are the network card models a VM config can name first, as model=MAC.
var nicModels = map[string]bool{"virtio": true, "e1000": true, "e1000e": true, "rtl8139": true, "vmxnet3": true,
	"i82551": true, "i82557b": true, "i82559er": true, "ne2k_isa": true, "ne2k_pci": true, "pcnet": true}

// parseConfig reads a guest config map from /nodes/{node}/{type}/{vmid}/config.
func parseConfig(kind string, cfg map[string]any, storageType func(string) string) guestConfig {
	var gc guestConfig
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys) // same order every time: net0 before net1, mp0 before rootfs
	if f, ok := cfg["agent"].(float64); ok {
		gc.AgentEnabled = f != 0
	}
	for _, k := range keys {
		v, ok := cfg[k].(string)
		if !ok {
			continue // numbers such as cores and memory come from /cluster/resources
		}
		switch {
		case k == "ostype":
			gc.OSType = v
		case k == "meta":
			_, opts := splitOpts(v)
			if t, err := strconv.ParseInt(opts["ctime"], 10, 64); err == nil && t > 0 {
				gc.Created = t
			}
		case k == "agent" && kind == "qemu":
			first, opts := splitOpts(v)
			gc.AgentEnabled = first == "1" || opts["enabled"] == "1"
		case kind == "qemu" && vmDiskKey.MatchString(k):
			vol, opts := splitOpts(v)
			if opts["media"] == "cdrom" || vol == "none" || vol == "" {
				continue
			}
			mv := model.Volume{Key: k, SizeBytes: parseSize(opts["size"])}
			if strings.HasPrefix(vol, "/") {
				mv.BindMount = true // a raw host device or file handed to the VM
				gc.Passthrough = true
			} else if st, _, ok := strings.Cut(vol, ":"); ok {
				mv.Storage = st
				mv.StorageType = storageType(st)
			}
			gc.Volumes = append(gc.Volumes, mv)
		case kind == "lxc" && ctVolKey.MatchString(k):
			vol, opts := splitOpts(v)
			if k == "rootfs" && vol == "" {
				continue
			}
			mv := model.Volume{Key: k, SizeBytes: parseSize(opts["size"])}
			if strings.HasPrefix(vol, "/") {
				mv.BindMount = true
			} else if st, _, ok := strings.Cut(vol, ":"); ok {
				mv.Storage = st
				mv.StorageType = storageType(st)
			}
			gc.Volumes = append(gc.Volumes, mv)
		case netKey.MatchString(k):
			_, opts := splitOpts(v)
			nic := model.NIC{Key: k, Bridge: opts["bridge"], VLAN: opts["tag"]}
			if kind == "lxc" {
				nic.Model, nic.MAC = "veth", opts["hwaddr"]
			} else if m := opts["model"]; m != "" {
				nic.Model, nic.MAC = m, opts["macaddr"]
			} else {
				// a VM names its card first, as virtio=BC:24:11:..
				first := strings.SplitN(v, ",", 2)[0]
				if m, mac, ok := strings.Cut(first, "="); ok && nicModels[m] {
					nic.Model, nic.MAC = m, mac
				}
			}
			nic.MAC = strings.ToLower(strings.TrimSpace(nic.MAC))
			gc.NICs = append(gc.NICs, nic)
			// containers put name= first, so read bridge and tag from the options
			if br := opts["bridge"]; br != "" {
				n := br
				if nic.VLAN != "" {
					n += "." + nic.VLAN
				}
				gc.Networks = append(gc.Networks, n)
			}
		case passKey.MatchString(k):
			if strings.HasPrefix(k, "usb") && !strings.Contains(v, "host=") && !strings.Contains(v, "mapping=") {
				continue // spice USB redirection, not a host device
			}
			gc.Passthrough = true
		}
	}
	if kind == "qemu" {
		gc.BootBus = bootBus(cfg, gc.Volumes)
	}
	return gc
}

// bootBus works out how the VM's boot disk is attached: virtio (VirtIO block),
// vscsi (SCSI on a VirtIO SCSI controller), scsi (any other SCSI controller), sata or ide.
func bootBus(cfg map[string]any, vols []model.Volume) string {
	disks := map[string]bool{}
	for _, v := range vols {
		if v.Key != "efidisk0" && v.Key != "tpmstate0" {
			disks[v.Key] = true
		}
	}
	var order []string
	if b, _ := cfg["boot"].(string); b != "" {
		_, opts := splitOpts(b)
		if o := opts["order"]; o != "" {
			order = strings.Split(o, ";")
		}
	}
	if bd, _ := cfg["bootdisk"].(string); bd != "" {
		order = append(order, bd)
	}
	key := ""
	for _, k := range order {
		if disks[strings.TrimSpace(k)] {
			key = strings.TrimSpace(k)
			break
		}
	}
	if key == "" {
		for _, prefix := range []string{"virtio", "scsi", "sata", "ide"} {
			for _, v := range vols {
				if disks[v.Key] && strings.HasPrefix(v.Key, prefix) && (key == "" || v.Key < key) {
					key = v.Key
				}
			}
			if key != "" {
				break
			}
		}
	}
	switch {
	case key == "":
		return ""
	case strings.HasPrefix(key, "virtio"):
		return "virtio"
	case strings.HasPrefix(key, "scsi"):
		hw, _ := cfg["scsihw"].(string)
		if strings.HasPrefix(hw, "virtio-scsi") {
			return "vscsi"
		}
		return "scsi" // Proxmox defaults to an emulated LSI controller
	case strings.HasPrefix(key, "sata"):
		return "sata"
	}
	return "ide"
}

// isWindows reads the guest OS type Proxmox was told: wxp, w2k, w2k3, w2k8, wvista, win7 and later.
func isWindows(ostype string) bool {
	return strings.HasPrefix(ostype, "w")
}

// Storage types KVMDR does not cover yet, by guest kind.
var (
	cephTypes = map[string]bool{"rbd": true, "cephfs": true}
	// Container volumes KVMDR protects today: LVM and LVM thin.
	ctSupported = map[string]bool{"lvm": true, "lvmthin": true}
	// Storage a recovered VM or container can run from at the DR site.
	DRTargetTypes = map[string]bool{"lvm": true, "lvmthin": true, "zfspool": true}
)

// addFlag adds f to the guest once.
func addFlag(g *model.Guest, f string) {
	for _, x := range g.Flags {
		if x == f {
			return
		}
	}
	g.Flags = append(g.Flags, f)
}

// flagsFor works out the report flags for one guest.
func flagsFor(g *model.Guest, passthrough bool) {
	add := func(f string) { addFlag(g, f) }
	if g.Template {
		add("template")
	}
	if passthrough {
		add("passthrough")
	}
	for _, v := range g.Volumes {
		if v.BindMount && g.Type == "lxc" {
			add("bind_mount")
			continue
		}
		if cephTypes[v.StorageType] {
			add("ceph")
		}
		if g.Type == "lxc" && v.StorageType != "" && !ctSupported[v.StorageType] && !cephTypes[v.StorageType] {
			add("ct_storage")
		}
	}
	switch {
	case g.HistoryDays <= 0:
		add("no_history")
	case g.HistoryDays < 1:
		add("short_history")
	}
	if g.VirtIO == "missing" {
		add("virtio_missing")
	}
}

// virtioVerdict judges from the config whether a Windows VM has the VirtIO drivers:
// it boots from a VirtIO disk and every network card is VirtIO, or it does not.
func virtioVerdict(g *model.Guest) string {
	if !g.Windows || g.Type != "qemu" {
		return ""
	}
	for _, n := range g.NICs {
		if n.Model != "" && n.Model != "virtio" {
			return "missing"
		}
	}
	switch g.BootBus {
	case "virtio", "vscsi":
		return "yes"
	case "scsi", "sata", "ide":
		return "missing"
	}
	return "unknown"
}
