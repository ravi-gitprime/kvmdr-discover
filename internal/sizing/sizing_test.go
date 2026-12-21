package sizing

import (
	"math"
	"strings"
	"testing"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > math.Abs(want)*1e-9+1e-6 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

// The same inputs as the KVMDR calculator: 10 TB protected, 2% daily change.
func TestCalculatorFormulas(t *testing.T) {
	s := Calculate(10e12, 200e9, 0, 0)
	near(t, "replica", s.Replica, 10e12)
	near(t, "dr snapshots", s.DRSnap, 3e12)
	near(t, "simulation", s.Sim, 10e12)
	near(t, "simulation snapshots", s.SimSnap, 350e9)
	near(t, "target", s.Target, 23.35e12)
	near(t, "journal", s.Journal, 12e12)
	near(t, "archive", s.Archive, 0)
	near(t, "share", s.Share, 22e12)
	near(t, "overhead", s.Overhead, 0.4535e12)
	near(t, "total", s.Total, 45.8035e12)
	near(t, "avg mbps", s.AvgMbps, 200*8000.0/86400)

	// archive points: monthly point is min(data, daily*30*0.25), yearly min(data, daily*365*0.25)
	a := Calculate(10e12, 200e9, 12, 3)
	near(t, "archive", a.Archive, 10e12+1.5e12*12+10e12*3)
	// limits on the counts
	b := Calculate(10e12, 200e9, 99, 99)
	near(t, "capped archive", b.Archive, 10e12+1.5e12*24+10e12*10)
}

func TestSumAndFit(t *testing.T) {
	gib := uint64(1 << 30)
	prod := model.Cluster{ID: "p", Label: "Prod", Role: model.RoleProduction,
		Nodes: []model.Node{{Name: "a", Online: true, Threads: 32, MemTotal: 256 * gib}},
		Guests: []model.Guest{
			{ID: "qemu/1", VMID: 1, Type: "qemu", Node: "a", VCPUs: 8, MemBytes: 64 * gib, UsedBytesEst: 100e9, ProvisionedBytes: 200e9, WriteAvgBps: 1e6, Protect: true, Tier: 1, Networks: []string{"vmbr0", "vmbr9.5"}},
			{ID: "qemu/2", VMID: 2, Type: "qemu", Node: "a", VCPUs: 4, MemBytes: 300 * gib, UsedBytesEst: 50e9, ProvisionedBytes: 50e9, Protect: true, Tier: 2},
			{ID: "qemu/3", VMID: 3, Type: "qemu", Node: "a", Template: true, Protect: true},
			{ID: "lxc/4", VMID: 4, Type: "lxc", Node: "a", VCPUs: 1, MemBytes: gib, UsedBytesEst: 1e9, Protect: false},
		},
		WritePeakSeries: []model.Point{{T: 1, V: 5e6}, {T: 2, V: 9e6}}}
	dr := model.Cluster{ID: "d", Label: "DR", Role: model.RoleDR,
		Nodes:    []model.Node{{Name: "x", Online: true, Threads: 16, MemTotal: 128 * gib, Bridges: []model.Bridge{{Name: "vmbr0"}}}, {Name: "y", Online: true, Threads: 16, MemTotal: 128 * gib}},
		Storages: []model.Storage{{Name: "thin", Type: "lvmthin", Nodes: []string{"x", "y"}, Total: 4e12, Used: 1e12}}}
	r := &model.Report{Clusters: []model.Cluster{prod, dr}, DRTarget: model.DRTarget{Mode: "cluster"}}
	w := Sum(r)
	if w.Guests != 2 || w.VMs != 2 || w.Containers != 0 {
		t.Fatalf("protected guests: %+v", w)
	}
	near(t, "used", w.Used, 150e9)
	near(t, "daily", w.Daily, 86.4e9)
	st := Calculate(w.Basis("used"), w.Daily, 0, 0)
	f := DRFit(r, st, w)
	got := map[string]string{}
	for _, c := range f.Checks {
		got[c.Key] = c.Status
	}
	want := map[string]string{"ram": Fail, "placement": Fail, "cpu": OK, "storage_type": OK, "repository": Unknown, "networks": Warn}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("check %s = %s, want %s (%+v)", k, got[k], v, f.Checks)
		}
	}
	none := DRFit(&model.Report{Clusters: []model.Cluster{prod}, DRTarget: model.DRTarget{Mode: "none"}}, st, w)
	if none.Mode != "none" || none.Req == nil || none.Req.Cores4to1 != 3 {
		t.Fatalf("requirements: %+v", none.Req)
	}
}

// With a DR site guest protected, the plan has a second direction, sized and
// checked against production, and the totals add both up.
func TestPlanBothWays(t *testing.T) {
	gib := uint64(1 << 30)
	prod := model.Cluster{ID: "p", Label: "Prod", Role: model.RoleProduction,
		Nodes:    []model.Node{{Name: "a", Online: true, Threads: 32, MemTotal: 256 * gib, MemUsed: 64 * gib, Bridges: []model.Bridge{{Name: "vmbr0"}}}},
		Storages: []model.Storage{{Name: "thin", Type: "lvmthin", Nodes: []string{"a"}, Total: 4e12, Used: 1e12}},
		Guests: []model.Guest{
			{ID: "qemu/1", VMID: 1, Type: "qemu", Node: "a", VCPUs: 4, MemBytes: 16 * gib, UsedBytesEst: 100e9, WriteAvgBps: 1e6, Protect: true, Networks: []string{"vmbr0"}},
		}}
	dr := model.Cluster{ID: "d", Label: "DR", Role: model.RoleDR,
		Nodes:    []model.Node{{Name: "x", Online: true, Threads: 16, MemTotal: 128 * gib, Bridges: []model.Bridge{{Name: "vmbr0"}}}},
		Storages: []model.Storage{{Name: "thin", Type: "lvmthin", Nodes: []string{"x"}, Total: 4e12, Used: 1e12}},
		Guests: []model.Guest{
			{ID: "qemu/9", VMID: 9, Type: "qemu", Node: "x", VCPUs: 2, MemBytes: 8 * gib, UsedBytesEst: 50e9, WriteAvgBps: 2e6, Networks: []string{"vmbr0"}},
		}}
	r := &model.Report{Clusters: []model.Cluster{prod, dr}, DRTarget: model.DRTarget{Mode: "cluster"}, SizingBasis: "used"}
	if p := MakePlan(r); p.Both() || len(p.Dirs) != 1 || p.Work.Guests != 1 {
		t.Fatalf("one way: %+v", p)
	}
	r.Clusters[1].Guests[0].Protect = true
	p := MakePlan(r)
	if !p.Both() || p.Work.Guests != 2 {
		t.Fatalf("both ways: %d directions, %d guests", len(p.Dirs), p.Work.Guests)
	}
	back := p.Dirs[1]
	if back.From != model.RoleDR || back.Fit.Mode != "back" || back.Work.Guests != 1 || len(back.Fit.Nodes) != 1 || back.Fit.Nodes[0].Name != "a" {
		t.Fatalf("back direction: %+v", back)
	}
	near(t, "data both ways", p.Store.Data, 150e9)
	near(t, "total both ways", p.Store.Total, p.Dirs[0].Store.Total+back.Store.Total)
	near(t, "busier direction", p.AvgMbps, back.Store.AvgMbps)
	for _, c := range back.Fit.Checks {
		if c.Key == "repository" && c.Status != Unknown {
			t.Errorf("the repository at production was not asked about: %s", c.Status)
		}
	}
}

func TestRepository(t *testing.T) {
	r := &model.Report{Clusters: []model.Cluster{
		{ID: "p", Label: "Head office", Role: model.RoleProduction, Storages: []model.Storage{
			{Name: "local", Type: "dir", Total: 100, Used: 10},
			{Name: "san", Type: "lvm", Shared: true, Total: 8e12, Used: 2e12},
			{Name: "thick", Type: "lvm", Total: 1e12},
			{Name: "ceph", Type: "rbd", Shared: true, Total: 9e12},
			{Name: "pbs", Type: "pbs", Shared: true, Total: 9e12},
			{Name: "lun", Type: "iscsi", Shared: true},
		}},
		{ID: "d", Label: "Osaka DR", Role: model.RoleDR, Storages: []model.Storage{
			{Name: "nfs", Type: "nfs", Shared: true, Total: 120e12, Used: 30e12},
			{Name: "mnt", Type: "dir", Shared: true, Total: 5e12, Used: 6e12},
		}},
	}}
	var got []string
	for _, c := range RepoChoices(r) {
		got = append(got, c.ClusterLabel+"/"+c.Storage)
	}
	if strings.Join(got, " ") != "Osaka DR/mnt Osaka DR/nfs Head office/lun Head office/san" {
		t.Fatalf("choices: %v", got)
	}
	ch := RepoChoices(r)
	if ch[0].Free != 0 || ch[1].Free != 90e12 || ch[2].Free != -1 {
		t.Fatalf("free: %v %v %v", ch[0].Free, ch[1].Free, ch[2].Free)
	}

	r.Answers = model.Answers{RepoState: RepoExists, RepoStorage: RepoKey("d", "nfs"), Repository: "fc", RepoFreeTB: 1}
	if info := Repo(r); info.Found == nil || info.Found.Storage != "nfs" || info.Free != 90e12 {
		t.Fatalf("exists: %+v", info)
	}
	r.Answers = model.Answers{RepoState: RepoExists, RepoStorage: RepoKey("d", "gone")}
	if info := Repo(r); info.State != "" || info.Free != -1 {
		t.Fatalf("a storage no longer found counts as not answered: %+v", info)
	}
	r.Answers = model.Answers{Repository: "fc", RepoFreeTB: 2} // saved before 1.0.2
	if info := Repo(r); info.State != RepoPlanned || info.Kind != "fc" || info.Free != 2e12 {
		t.Fatalf("planned: %+v", info)
	}
	r.Answers = model.Answers{}
	if info := Repo(r); info.State != "" || info.Free != -1 {
		t.Fatalf("none: %+v", info)
	}
}
