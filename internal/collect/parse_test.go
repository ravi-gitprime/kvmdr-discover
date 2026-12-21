package collect

import (
	"testing"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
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

func TestParseConfigDetails(t *testing.T) {
	st := func(string) string { return "lvmthin" }
	vm := parseConfig("qemu", map[string]any{
		"meta":    "creation-qemu=9.2.0,ctime=1766000000",
		"agent":   "enabled=1,fstrim_cloned_disks=1",
		"ostype":  "win11",
		"boot":    "order=ide2;virtio0;net0",
		"ide2":    "none,media=cdrom",
		"virtio0": "local-lvm:vm-1-disk-0,size=60G",
		"scsi0":   "local-lvm:vm-1-disk-1,size=10G",
		"net0":    "virtio=BC:24:11:AA:BB:CC,bridge=vmbr1,tag=20,firewall=1",
		"net1":    "model=e1000,macaddr=BC:24:11:00:00:01,bridge=vmbr0",
	}, st)
	if vm.Created != 1766000000 || !vm.AgentEnabled || vm.BootBus != "virtio" || len(vm.NICs) != 2 {
		t.Fatalf("vm: %+v", vm)
	}
	if n := vm.NICs[0]; n.Model != "virtio" || n.MAC != "bc:24:11:aa:bb:cc" || n.Bridge != "vmbr1" || n.VLAN != "20" {
		t.Errorf("net0: %+v", n)
	}
	if n := vm.NICs[1]; n.Model != "e1000" || n.MAC != "bc:24:11:00:00:01" {
		t.Errorf("net1: %+v", n)
	}
	for _, c := range []struct {
		cfg  map[string]any
		want string
	}{
		{map[string]any{"scsi0": "x:vm-1-disk-0,size=1G", "scsihw": "virtio-scsi-single"}, "vscsi"},
		{map[string]any{"scsi0": "x:vm-1-disk-0,size=1G"}, "scsi"}, // Proxmox defaults to LSI
		{map[string]any{"sata0": "x:vm-1-disk-0,size=1G", "ide0": "x:vm-1-disk-1,size=1G"}, "sata"},
		{map[string]any{"ide0": "x:vm-1-disk-0,size=1G", "bootdisk": "ide0"}, "ide"},
		{map[string]any{"efidisk0": "x:vm-1-disk-9,size=1M", "virtio1": "x:vm-1-disk-0,size=1G"}, "virtio"},
	} {
		if got := parseConfig("qemu", c.cfg, st).BootBus; got != c.want {
			t.Errorf("boot bus of %v: %q, want %q", c.cfg, got, c.want)
		}
	}
	if parseConfig("qemu", map[string]any{"agent": "0"}, st).AgentEnabled || !parseConfig("qemu", map[string]any{"agent": float64(1)}, st).AgentEnabled {
		t.Error("agent flag")
	}
	ct := parseConfig("lxc", map[string]any{"net0": "name=eth0,bridge=vmbr0,hwaddr=BC:24:11:01:02:03,ip=dhcp,type=veth"}, st)
	if len(ct.NICs) != 1 || ct.NICs[0].Model != "veth" || ct.NICs[0].MAC != "bc:24:11:01:02:03" {
		t.Errorf("container nic: %+v", ct.NICs)
	}
}

func TestVirtIOVerdict(t *testing.T) {
	g := func(bus string, nics ...string) *model.Guest {
		x := &model.Guest{Type: "qemu", Windows: true, BootBus: bus}
		for _, n := range nics {
			x.NICs = append(x.NICs, model.NIC{Model: n})
		}
		return x
	}
	for _, c := range []struct {
		g    *model.Guest
		want string
	}{
		{g("vscsi", "virtio"), "yes"},
		{g("virtio", "virtio", "virtio"), "yes"},
		{g("ide", "virtio"), "missing"},
		{g("vscsi", "e1000"), "missing"},
		{g("scsi", "virtio"), "missing"},
		{g("", "virtio"), "unknown"},
		{&model.Guest{Type: "qemu", BootBus: "ide"}, ""}, // not Windows
	} {
		if got := virtioVerdict(c.g); got != c.want {
			t.Errorf("%+v: %q, want %q", c.g, got, c.want)
		}
	}
}

func TestAgentStatus(t *testing.T) {
	api := func(code int, msg string) error { return &pve.APIError{Status: code, Msg: msg} }
	for _, c := range []struct {
		enabled, running bool
		major            int
		err              error
		want             string
	}{
		{false, true, 9, nil, "not_enabled"},
		{true, false, 9, nil, "stopped"},
		{true, true, 8, nil, "not_checked"},
		{true, true, 9, nil, ""},
		{true, true, 9, api(500, "QEMU guest agent is not running"), "not_answering"},
		{true, true, 9, api(500, "VM 100 is not running"), "stopped"},
		{true, true, 9, api(500, "No QEMU guest agent configured"), "not_enabled"},
		{true, true, 9, api(403, "Permission check failed"), "not_checked"},
	} {
		if got := agentStatus(c.enabled, c.running, c.major, c.err); got != c.want {
			t.Errorf("%+v: %q, want %q", c, got, c.want)
		}
	}
}
