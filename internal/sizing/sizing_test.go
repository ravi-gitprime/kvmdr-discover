package sizing

import (
	"math"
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
