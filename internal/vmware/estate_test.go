package vmware

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/ravi-gitprime/kvmdr-discover/internal/mockvc"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

func readEstate(t *testing.T) *model.VCenter {
	t.Helper()
	s, err := mockvc.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	sum := sha256.Sum256(s.Cert())
	c, err := Dial(context.Background(), s.URL.Host, "user", "pass", sum[:])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	vc := &model.VCenter{}
	if err := Collect(context.Background(), c, vc, &Progress{}); err != nil {
		t.Fatal(err)
	}
	return vc
}

func TestEstatePlans(t *testing.T) {
	vc := readEstate(t)
	local := LocalDatastores(vc)
	got := map[string]model.VM{}
	for _, vm := range vc.VMs {
		vm.Plan = PlanVM(&vm, model.MigSettings{LinkMbps: 1000, SyncMinutes: 60}, local)
		got[vm.Name] = vm
	}
	want := map[string]string{
		"sql01": Warm, "web01": Warm, "app02": Cold, "vdi-gold": Cold, "legacy-bsd": Cold,
		"oracle-rac1": Blocked, "file01": Warm, "dns02": Warm,
	}
	for name, m := range want {
		vm, ok := got[name]
		if !ok {
			t.Fatalf("%s not read", name)
		}
		if vm.Plan.Method != m {
			t.Errorf("%s: method %s, want %s (blockers %v notes %v)", name, vm.Plan.Method, m, vm.Plan.Blockers, vm.Plan.Notes)
		}
	}
	sql := got["sql01"]
	if !sql.VTPM || !sql.SecureBoot || sql.Firmware != "efi" || !sql.CBT || sql.Snapshots != 1 || sql.OSFamily != "windows" {
		t.Errorf("sql01 read wrong: %+v", sql)
	}
	if sql.Disks[0].Provisioning != "thin" || sql.Disks[1].Provisioning != "eager_zeroed" {
		t.Errorf("sql01 disks: %+v", sql.Disks)
	}
	if sql.Plan.Drivers != "virtio_inject" || !has(sql.Plan.Notes, "n.vtpm") || !has(sql.Plan.Notes, "n.thick") {
		t.Errorf("sql01 plan: %+v", sql.Plan)
	}
	if f := got["file01"]; !f.Plan.VSAN || f.Disks[0].DSType != "vsan" || f.Snapshots != 3 {
		t.Errorf("file01 vSAN not seen: %+v %+v", f.Disks, f.Plan)
	}
	if w := got["web01"]; w.CBT || !has(w.Plan.Notes, "n.cbt_off") {
		t.Errorf("web01 CBT: %+v", w.Plan)
	}
	if a := got["app02"]; !has(a.Plan.Notes, "n.independent") || a.Disks[1].Mode != "independent_persistent" {
		t.Errorf("app02: %+v", a.Plan)
	}
	if o := got["oracle-rac1"]; !has(o.Plan.Blockers, "b.rdm_physical") {
		t.Errorf("oracle-rac1: %+v", o.Plan)
	}
	if b := got["legacy-bsd"]; b.Plan.Drivers != "manual" || b.OSFamily != "other" {
		t.Errorf("legacy-bsd: %+v", b.Plan)
	}
	if d := got["dns02"]; !has(d.Plan.Notes, "n.no_tools") {
		t.Errorf("dns02: %+v", d.Plan)
	}
	// thin disks copy only what is allocated
	if w := got["web01"]; w.Plan.CopyBytes != 40<<30*30/100 {
		t.Errorf("web01 copy bytes %d", w.Plan.CopyBytes)
	}
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
