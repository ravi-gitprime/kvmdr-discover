package collect

import (
	"testing"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

func TestParseConfig(t *testing.T) {
	types := map[string]string{"local-lvm": "lvmthin", "ceph": "rbd", "tank": "zfspool"}
	st := func(s string) string { return types[s] }
	vm := parseConfig("qemu", map[string]any{
		"scsi0": "local-lvm:vm-100-disk-0,iothread=1,size=32G", "virtio1": "ceph:vm-100-disk-1,size=1T",
		"ide2": "none,media=cdrom", "sata0": "/dev/disk/by-id/ata-X,size=500G", "efidisk0": "local-lvm:vm-100-disk-2,size=4M",
		"net0": "virtio=BC:24:11:00:00:01,bridge=vmbr0,tag=20", "hostpci0": "0000:3b:00.0", "usb0": "spice", "cores": 4.0, "ostype": "l26",
	}, st)
	if len(vm.Volumes) != 4 || !vm.Passthrough || vm.OSType != "l26" || len(vm.Networks) != 1 || vm.Networks[0] != "vmbr0.20" {
		t.Fatalf("vm: %+v", vm)
	}
	ct := parseConfig("lxc", map[string]any{
		"rootfs": "tank:subvol-200-disk-0,size=8G", "mp0": "/srv/data,mp=/data", "net0": "name=eth0,bridge=vmbr1,ip=dhcp",
		"memory": 512.0,
	}, st)
	if len(ct.Volumes) != 2 || !ct.Volumes[0].BindMount || ct.Networks[0] != "vmbr1" || ct.Volumes[1].SizeBytes != 8<<30 {
		t.Fatalf("ct: %+v", ct)
	}
	g := &model.Guest{Type: "lxc", Volumes: ct.Volumes, HistoryDays: 30}
	flagsFor(g, false)
	if len(g.Flags) != 2 || !hasFlag(g, "bind_mount") || !hasFlag(g, "ct_storage") {
		t.Fatalf("flags: %v", g.Flags)
	}
	if parseSize("1.5T") != uint64(1.5*(1<<40)) || parseSize("512M") != 512<<20 || parseSize("x") != 0 {
		t.Fatal("sizes")
	}
}

func hasFlag(g *model.Guest, f string) bool {
	for _, x := range g.Flags {
		if x == f {
			return true
		}
	}
	return false
}
