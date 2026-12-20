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
	Volumes     []model.Volume
	Networks    []string
	Passthrough bool
	OSType      string
}

// parseConfig reads a guest config map from /nodes/{node}/{type}/{vmid}/config.
func parseConfig(kind string, cfg map[string]any, storageType func(string) string) guestConfig {
	var gc guestConfig
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys) // same order every time: net0 before net1, mp0 before rootfs
	for _, k := range keys {
		v, ok := cfg[k].(string)
		if !ok {
			continue // numbers such as cores and memory come from /cluster/resources
		}
		switch {
		case k == "ostype":
			gc.OSType = v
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
			// containers put name= first, so read bridge and tag from the options
			if br := opts["bridge"]; br != "" {
				n := br
				if tag := opts["tag"]; tag != "" {
					n += "." + tag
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
	return gc
}

// Storage types KVMDR does not cover yet, by guest kind.
var (
	cephTypes = map[string]bool{"rbd": true, "cephfs": true}
	// Container volumes KVMDR protects today: LVM and LVM thin.
	ctSupported = map[string]bool{"lvm": true, "lvmthin": true}
	// Storage a recovered VM or container can run from at the DR site.
	DRTargetTypes = map[string]bool{"lvm": true, "lvmthin": true, "zfspool": true}
)

// flagsFor works out the report flags for one guest.
func flagsFor(g *model.Guest, passthrough bool) {
	add := func(f string) {
		for _, x := range g.Flags {
			if x == f {
				return
			}
		}
		g.Flags = append(g.Flags, f)
	}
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
	if g.HistoryDays < 1 {
		add("no_history")
	}
}
