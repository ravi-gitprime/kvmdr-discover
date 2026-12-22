package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/mockpve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/mockvc"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/report"
	"github.com/ravi-gitprime/kvmdr-discover/internal/vmware"
)

// TestMigratorReport reads the simulated vCenter and a fake Proxmox target and
// builds the migration PDF in every language. Set PDF_OUT to keep the files.
func TestMigratorReport(t *testing.T) {
	vs, err := mockvc.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vs.Close()
	sum := sha256.Sum256(vs.Cert())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := vmware.Dial(ctx, vs.URL.Host, mockvc.User, mockvc.Password, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	vc := model.VCenter{ID: "v1", Label: "Head office"}
	if err := vmware.Collect(ctx, conn, &vc, &vmware.Progress{}); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	for i := range vc.VMs {
		vc.VMs[i].Include = vmware.DefaultInclude(&vc.VMs[i])
	}

	dr := mockpve.Start(mockpve.DRSite())
	defer dr.Close()
	tgt := read(t, dr, "t1", "Proxmox new", model.RoleDR)

	rep := &model.MigReport{Sources: []model.VCenter{vc}, Targets: []model.Cluster{tgt},
		Settings: model.MigSettings{Company: "Acme Ltd", LinkMbps: 1000, SyncMinutes: 60, TargetID: "t1"}}
	out := os.Getenv("PDF_OUT")
	for _, anon := range []bool{false, true} {
		rep.Anonymised = anon
		for _, lang := range []string{"en", "ja", "ko"} {
			pdf, err := report.BuildMig(rep, report.Options{Lang: lang, Version: "test", Now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)})
			if err != nil {
				t.Fatalf("%s: %v", lang, err)
			}
			if !bytes.HasPrefix(pdf, []byte("%PDF")) || !bytes.Contains(pdf, []byte(report.MigDataFile)) {
				t.Fatalf("%s: not a PDF with the plan attached", lang)
			}
			if anon && bytes.Contains(pdf, []byte("sql01")) {
				t.Fatalf("%s: anonymised PDF names a VM", lang)
			}
			if out != "" {
				name := "migrator-" + lang
				if anon {
					name += "-anon"
				}
				if err := os.WriteFile(filepath.Join(out, name+".pdf"), pdf, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
