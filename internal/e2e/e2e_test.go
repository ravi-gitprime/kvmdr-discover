// Package e2e reads fake Proxmox clusters the way the container does and
// builds the PDF in every language.
package e2e

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/collect"
	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/mockpve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/report"
)

func read(t *testing.T, s *mockpve.Server, id, label, role string) model.Cluster {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	info, err := pve.Probe(ctx, s.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	pin, err := pve.ParseFingerprint(info.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	c, err := pve.New(s.Endpoint(), s.TokenID(), s.Secret(), pin)
	if err != nil {
		t.Fatal(err)
	}
	cl := model.Cluster{ID: id, Label: label, Role: role}
	var prog collect.Progress
	if err := collect.Collect(ctx, c, &cl, collect.Options{}, &prog); err != nil {
		t.Fatal(err)
	}
	if s.Bad.Load() != 0 {
		t.Fatalf("%d requests were not GET", s.Bad.Load())
	}
	return cl
}

func TestReadAndReport(t *testing.T) {
	prod := mockpve.Start(mockpve.Production())
	defer prod.Close()
	dr := mockpve.Start(mockpve.DRSite())
	defer dr.Close()
	branch := mockpve.Start(mockpve.Standalone8())
	defer branch.Close()

	p := read(t, prod, "c1", "Head office", model.RoleProduction)
	d := read(t, dr, "c2", "Osaka DR", model.RoleDR)
	b := read(t, branch, "c3", "Branch", model.RoleProduction)

	if len(p.Nodes) != 3 || len(p.Guests) != 66 || p.Ceph == nil || p.Name != "prod-cl" {
		t.Fatalf("production read wrong: %d nodes, %d guests, ceph %v, name %q", len(p.Nodes), len(p.Guests), p.Ceph != nil, p.Name)
	}
	flags := map[string]bool{}
	for _, g := range p.Guests {
		for _, f := range g.Flags {
			flags[f] = true
		}
		if g.VMID == 230 && g.UsedBytesEst != 90<<30 {
			t.Errorf("container used size: %d", g.UsedBytesEst)
		}
	}
	for _, f := range []string{"passthrough", "bind_mount", "ceph", "ct_storage", "no_history", "template"} {
		if !flags[f] {
			t.Errorf("flag %s not found", f)
		}
	}
	if b.Name != "branch01" || b.Version != "8.4.1" {
		t.Errorf("standalone: %q %q", b.Name, b.Version)
	}
	for _, g := range b.Guests {
		if g.HistoryDays < 29 {
			t.Errorf("PVE 8 history of %d is %.1f days", g.VMID, g.HistoryDays)
		}
	}

	rep := &model.Report{
		Clusters: []model.Cluster{p, d, b},
		Answers: model.Answers{Company: "Contoso Manufacturing", Contact: "Aiko Tanaka", Email: "aiko@example.com", Country: "Japan",
			DRSite: "existing", LinkMbps: 1000, DistanceKm: 420, RTOTier1: "15m", RTOTier2: "1h", RTOTier3: "24h",
			ArchiveMonthly: 12, ArchiveYearly: 3, Compliance: []string{"ISO 27001", "FISC"}, ReIP: "yes", SimFrequency: "quarterly",
			CurrentTools: []string{"Proxmox Backup Server", "Veeam"}, Repository: "nfs", RepoFreeTB: 120, Notes: "本社とブランチ。"},
		DRTarget:    model.DRTarget{Mode: "cluster"},
		SizingBasis: "used",
	}
	out := os.Getenv("DISCOVER_OUT")
	for _, lang := range i18n.Langs {
		for _, anon := range []bool{false, true} {
			rep.Anonymised = anon
			pdf, err := report.Build(rep, report.Options{Lang: lang, Version: "1.0.0", Now: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)})
			if err != nil {
				t.Fatalf("%s: %v", lang, err)
			}
			if out != "" {
				name := "report-" + lang
				if anon {
					name += "-anon"
				}
				if err := os.WriteFile(filepath.Join(out, name+".pdf"), pdf, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.HasPrefix(pdf, []byte("%PDF-")) || len(pdf) < 20000 {
				t.Fatalf("%s: not a PDF (%d bytes)", lang, len(pdf))
			}
			if !bytes.Contains(pdf, []byte(report.DataFile)) || !bytes.Contains(pdf, []byte(report.GuestsFile)) {
				t.Fatalf("%s: attachments missing", lang)
			}
			if anon && bytes.Contains(pdf, []byte("gpu-render")) {
				t.Fatalf("%s: a guest name is in the anonymised PDF", lang)
			}
		}
	}
	if rep.Clusters[0].Guests[0].Name == "VM 100" {
		t.Fatal("anonymising changed the live data")
	}
}
