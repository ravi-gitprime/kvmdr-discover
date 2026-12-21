package mockpve

import (
	"fmt"
	"math/rand"
	"strings"
)

// Production is a three node Proxmox VE 9 cluster with Ceph, LVM thin, a shared
// thick LVM and a few guests that need review. Storage use follows the guests.
func Production() Env {
	rng := rand.New(rand.NewSource(7))
	nodes := []Node{}
	for i := 1; i <= 3; i++ {
		nodes = append(nodes, Node{Name: fmt.Sprintf("pve%d", i), Threads: 64, Sockets: 2, Cores: 32,
			Model: "Intel(R) Xeon(R) Gold 6338 CPU @ 2.00GHz", Mem: 512 * GiB, MemUsed: uint64(260+30*i) * GiB,
			Bridges: []string{"vmbr0", "vmbr1", "vmbr2"}})
	}
	env := Env{
		Version: "9.1.2",
		Cluster: "prod-cl",
		Nodes:   nodes,
		Ceph:    true,
		Backups: []map[string]any{
			{"id": "backup-1a2b", "type": "vzdump", "schedule": "21:00", "storage": "pbs", "all": 1, "mode": "snapshot", "enabled": 1},
			{"id": "backup-3c4d", "type": "vzdump", "schedule": "sat 02:00", "storage": "pbs", "pool": "finance", "mode": "snapshot", "enabled": 0},
		},
		Repl: []map[string]any{
			{"id": "120-0", "guest": 120, "target": "pve2", "schedule": "*/15", "type": "local", "jobnum": 0},
		},
	}
	names := []string{"web", "app", "db", "mail", "file", "erp", "crm", "ad", "print", "build", "git", "wiki", "mon", "log", "proxy", "vpn"}
	sizes := []int{32, 64, 64, 100, 100, 200, 200, 500, 1000}
	id := 100
	for i := 0; i < 48; i++ {
		node := nodes[i%3].Name
		size := sizes[rng.Intn(len(sizes))]
		kind := names[i%len(names)]
		g := Guest{VMID: id, Type: "qemu", Name: fmt.Sprintf("%s%02d", kind, i/len(names)+1), Node: node,
			Running: rng.Float64() > 0.06, Cores: []int{2, 4, 4, 8, 16}[rng.Intn(5)], Mem: uint64([]int{4, 8, 8, 16, 32}[rng.Intn(5)]) * GiB,
			Nets: []string{"vmbr0"}}
		store := []string{"local-lvm", "san-lvm", "san-lvm", "ceph-vm"}[rng.Intn(4)]
		if store == "ceph-vm" && i%4 != 0 {
			store = "san-lvm"
		}
		g.Disks = []string{fmt.Sprintf("%s:vm-%d-disk-0,iothread=1,size=%dG", store, id, size)}
		total := size
		if rng.Float64() > 0.75 {
			g.Disks = append(g.Disks, fmt.Sprintf("san-lvm:vm-%d-disk-1,size=%dG", id, size))
			total += size
		}
		// about 3% of the data written a day, with the usual spread
		g.WriteBps = float64(total) * GiB * 0.5 * 0.03 / 86400 * (0.4 + 1.2*rng.Float64())
		if i%5 == 0 {
			g.Nets = append(g.Nets, "vmbr1.20")
		}
		if i%11 == 0 {
			g.Nets = append(g.Nets, "vmbr2")
		}
		if kind == "db" {
			g.WriteBps *= 4
			g.Pool = "finance"
			g.Mem = 64 * GiB
		}
		if i%9 == 0 {
			g.HA = "started"
		}
		switch i % 4 {
		case 0, 1:
			g.Agent = "up"
			g.FSUsed = uint64(float64(total) * GiB * (0.25 + 0.3*rng.Float64()))
		case 2:
			g.Agent = "down"
		}
		env.Guests = append(env.Guests, g)
		id++
	}
	env.Guests = append(env.Guests,
		Guest{VMID: 160, Type: "qemu", Name: "gpu-render", Node: "pve1", Running: true, Cores: 16, Mem: 96 * GiB,
			Disks: []string{"local-lvm:vm-160-disk-0,size=400G"}, Nets: []string{"vmbr0"}, WriteBps: 4e5,
			Extra: map[string]string{"hostpci0": "0000:3b:00.0,pcie=1"}},
		Guest{VMID: 161, Type: "qemu", Name: "big-db", Node: "pve2", Running: true, Cores: 32, Mem: 256 * GiB,
			Disks: []string{"san-lvm:vm-161-disk-0,size=2T"}, Nets: []string{"vmbr0", "vmbr1.30"}, WriteBps: 3.5e6, Pool: "finance"},
		Guest{VMID: 162, Type: "qemu", Name: "old-app", Node: "pve3", Running: false, Cores: 2, Mem: 4 * GiB,
			Disks: []string{"san-lvm:vm-162-disk-0,size=80G"}, Nets: []string{"vmbr0"}},
		Guest{VMID: 9000, Type: "qemu", Name: "tmpl-debian13", Node: "pve1", Template: true, Cores: 2, Mem: 2 * GiB,
			Disks: []string{"local-lvm:base-9000-disk-0,size=20G"}, Nets: []string{"vmbr0"}},
		// Windows: one on IDE with an emulated card, one on VirtIO with the guest tools
		Guest{VMID: 163, Type: "qemu", Name: "win-legacy", Node: "pve1", Running: true, Cores: 4, Mem: 8 * GiB, OSType: "win10", Bus: "ide", NIC: "e1000",
			Disks: []string{"local-lvm:vm-163-disk-0,size=120G"}, Nets: []string{"vmbr0"}, WriteBps: 2e5},
		Guest{VMID: 164, Type: "qemu", Name: "win-sql", Node: "pve2", Running: true, Cores: 8, Mem: 32 * GiB, OSType: "win11", Agent: "up", FSUsed: 140 * GiB,
			Disks: []string{"san-lvm:vm-164-disk-0,size=300G"}, Nets: []string{"vmbr0", "vmbr1.20"}, WriteBps: 1.2e6},
		// made two days ago, on an ID whose old guest wrote a lot
		Guest{VMID: 165, Type: "qemu", Name: "new-web", Node: "pve3", Running: true, Cores: 2, Mem: 4 * GiB, Agent: "up", FSUsed: 6 * GiB,
			Disks: []string{"local-lvm:vm-165-disk-0,size=32G"}, Nets: []string{"vmbr0"}, WriteBps: 3e4, Created: 1766188800 - 2*86400, OldBps: 4e7},
		// made this morning
		Guest{VMID: 166, Type: "qemu", Name: "new-api", Node: "pve1", Running: true, Cores: 2, Mem: 4 * GiB,
			Disks: []string{"local-lvm:vm-166-disk-0,size=32G"}, Nets: []string{"vmbr0"}, WriteBps: 5e4, Created: 1766188800 - 6*3600},
		// HA on local ZFS with no replication job
		Guest{VMID: 170, Type: "qemu", Name: "ha-zfs", Node: "pve3", Running: true, Cores: 2, Mem: 4 * GiB, HA: "started",
			Disks: []string{"zfs-ct:vm-170-disk-0,size=50G"}, Nets: []string{"vmbr0"}, WriteBps: 5e4},
	)
	for i := 0; i < 12; i++ {
		id := 200 + i
		node := nodes[i%3].Name
		size := []int{8, 16, 32}[i%3]
		g := Guest{VMID: id, Type: "lxc", Name: fmt.Sprintf("ct-%s%d", []string{"dns", "ntp", "redis", "nginx"}[i%4], i), Node: node, Running: true,
			Cores: 2, Mem: 2 * GiB, Nets: []string{"vmbr0"}, WriteBps: float64(size) * GiB * 0.02 / 86400}
		g.Disks = []string{fmt.Sprintf("local-lvm:vm-%d-disk-0,size=%dG", id, size)}
		g.RootUsed = uint64(size) * GiB / 3
		env.Guests = append(env.Guests, g)
	}
	env.Guests = append(env.Guests,
		Guest{VMID: 230, Type: "lxc", Name: "ct-files", Node: "pve3", Running: true, Cores: 4, Mem: 8 * GiB,
			Disks: []string{"zfs-ct:subvol-230-disk-0,size=200G"}, Nets: []string{"vmbr0"}, WriteBps: 3e5, RootUsed: 90 * GiB},
		Guest{VMID: 231, Type: "lxc", Name: "ct-media", Node: "pve2", Running: true, Cores: 2, Mem: 4 * GiB,
			Disks: []string{"local-lvm:vm-231-disk-0,size=16G", "/mnt/media,mp=/media"}, Nets: []string{"vmbr0"}, WriteBps: 1e5, RootUsed: 5 * GiB},
		// KVMDR Discover itself, found by its MAC address
		Guest{VMID: 240, Type: "lxc", Name: "kvmdr-discover", Node: "pve1", Running: true, Cores: 1, Mem: GiB / 2,
			Disks: []string{"local-lvm:vm-240-disk-0,size=1G"}, Nets: []string{"vmbr0"}, WriteBps: 1e3, RootUsed: 16 << 20, MAC: DiscoverMAC},
	)
	var preferred []string
	for _, g := range env.Guests {
		if g.HA != "" {
			env.HA = append(env.HA, map[string]any{"sid": fmt.Sprintf("vm:%d", g.VMID), "state": g.HA, "type": "vm"})
			if g.Node == "pve1" {
				preferred = append(preferred, fmt.Sprintf("vm:%d", g.VMID))
			}
		}
	}
	env.HARules = []map[string]any{{"rule": "prefer-pve1", "type": "node-affinity", "resources": strings.Join(preferred, ","), "nodes": "pve1:2,pve2:1", "strict": 0}}

	// storage use from the guests' disks
	alloc := map[string]map[string]uint64{} // storage -> node -> bytes
	for _, g := range env.Guests {
		for _, d := range g.Disks {
			st, _, ok := strings.Cut(d, ":")
			if !ok || strings.HasPrefix(d, "/") {
				continue
			}
			if alloc[st] == nil {
				alloc[st] = map[string]uint64{}
			}
			alloc[st][g.Node] += sizeOf(d)
		}
	}
	sum := func(st string) uint64 {
		var t uint64
		for _, v := range alloc[st] {
			t += v
		}
		return t
	}
	thin := Storage{Name: "local-lvm", Type: "lvmthin", Content: "images,rootdir", PerNode: map[string][2]uint64{}}
	for _, n := range nodes {
		a := alloc["local-lvm"][n.Name]
		thin.PerNode[n.Name] = [2]uint64{3800 * GiB, a * 45 / 100}
	}
	env.Storages = []Storage{
		{Name: "local", Type: "dir", Content: "iso,vztmpl,backup", Total: 98 * GiB, Used: 21 * GiB},
		thin,
		{Name: "san-lvm", Type: "lvm", Shared: true, Content: "images", Total: sum("san-lvm") * 3 / 2, Used: sum("san-lvm")},
		{Name: "ceph-vm", Type: "rbd", Shared: true, Content: "images,rootdir", Total: 15e12, Used: sum("ceph-vm") * 40 / 100},
		{Name: "zfs-ct", Type: "zfspool", Content: "rootdir", Nodes: []string{"pve3"}, Total: 2e12, Used: 110 * GiB},
		{Name: "pbs", Type: "pbs", Shared: true, Content: "backup", Total: 60e12, Used: 21e12},
	}
	return env
}

// DiscoverMAC is the MAC address of the Discover container in Production.
const DiscoverMAC = "BC:24:11:DC:00:01"

// DRSite is a two node DR cluster without vmbr2.
func DRSite() Env {
	tb := uint64(1e12)
	return Env{
		TokenID: "root@pam!discoverdr",
		Version: "9.1.2",
		Cluster: "dr-cl",
		Nodes: []Node{
			{Name: "dr1", Threads: 48, Sockets: 1, Cores: 24, Model: "AMD EPYC 9254 24-Core Processor", Mem: 384 * GiB, MemUsed: 20 * GiB, Bridges: []string{"vmbr0", "vmbr1"}},
			{Name: "dr2", Threads: 48, Sockets: 1, Cores: 24, Model: "AMD EPYC 9254 24-Core Processor", Mem: 384 * GiB, MemUsed: 22 * GiB, Bridges: []string{"vmbr0", "vmbr1"}},
		},
		Storages: []Storage{
			{Name: "local", Type: "dir", Content: "iso,vztmpl", Total: 98 * GiB, Used: 12 * GiB},
			{Name: "dr-thin", Type: "lvmthin", Content: "images,rootdir", Total: 40 * tb, Used: 1 * tb},
			{Name: "dr-nfs", Type: "nfs", Shared: true, Content: "images,backup", Total: 120 * tb, Used: 30 * tb},
		},
		Guests: []Guest{
			{VMID: 100, Type: "qemu", Name: "dr-dc", Node: "dr1", Running: true, Cores: 2, Mem: 4 * GiB, Disks: []string{"dr-thin:vm-100-disk-0,size=60G"}, Nets: []string{"vmbr0"}, WriteBps: 2e4, Agent: "up", FSUsed: 12 * GiB},
			{VMID: 101, Type: "qemu", Name: "dr-files", Node: "dr2", Running: true, Cores: 4, Mem: 16 * GiB, Disks: []string{"dr-thin:vm-101-disk-0,size=500G"}, Nets: []string{"vmbr1.40"}, WriteBps: 4e5, Agent: "up", FSUsed: 210 * GiB},
		},
	}
}

// Standalone8 is a single Proxmox VE 8 host with local storage only.
func Standalone8() Env {
	return Env{
		Version: "8.4.1",
		Nodes:   []Node{{Name: "branch01", Threads: 16, Sockets: 1, Cores: 8, Model: "Intel(R) Xeon(R) E-2388G CPU @ 3.20GHz", Mem: 128 * GiB, MemUsed: 70 * GiB, Bridges: []string{"vmbr0"}}},
		Storages: []Storage{
			{Name: "local", Type: "dir", Content: "iso,vztmpl,images", Total: 400e9, Used: 120e9},
			{Name: "local-zfs", Type: "zfspool", Content: "images,rootdir", Total: 3.5e12, Used: 1.1e12},
		},
		Guests: []Guest{
			{VMID: 101, Type: "qemu", Name: "branch-fs", Node: "branch01", Running: true, Cores: 4, Mem: 16 * GiB, Disks: []string{"local-zfs:vm-101-disk-0,size=1T"}, Nets: []string{"vmbr0"}, WriteBps: 9e5, Agent: "up", FSUsed: 300 * GiB},
			{VMID: 102, Type: "qemu", Name: "branch-pos", Node: "branch01", Running: true, Cores: 2, Mem: 8 * GiB, Disks: []string{"local-zfs:vm-102-disk-0,size=120G"}, Nets: []string{"vmbr0"}, WriteBps: 3e5},
			{VMID: 103, Type: "lxc", Name: "branch-dns", Node: "branch01", Running: true, Cores: 1, Mem: 1 * GiB, Disks: []string{"local-zfs:subvol-103-disk-0,size=8G"}, Nets: []string{"vmbr0"}, WriteBps: 1e4, RootUsed: 2 * GiB},
		},
	}
}
