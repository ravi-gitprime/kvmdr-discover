// Package e2e reads fake Proxmox clusters the way the container does and
// builds the PDF in every language.
package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/collect"
	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
	"github.com/ravi-gitprime/kvmdr-discover/internal/mockpve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/report"
	"github.com/ravi-gitprime/kvmdr-discover/internal/sizing"
)

func read(t *testing.T, s *mockpve.Server, id, label, role string) model.Cluster {
	t.Helper()
	cl, err := readErr(s, id, label, role)
	if err != nil {
		t.Fatal(err)
	}
	if s.Bad.Load() != 0 {
		t.Fatalf("%d requests were not GET", s.Bad.Load())
	}
	return cl
}

func readErr(s *mockpve.Server, id, label, role string) (model.Cluster, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	info, err := pve.Probe(ctx, s.Endpoint())
	if err != nil {
		return model.Cluster{}, err
	}
	pin, err := pve.ParseFingerprint(info.SHA256)
	if err != nil {
		return model.Cluster{}, err
	}
	c, err := pve.New(s.Endpoint(), s.TokenID(), s.Secret(), pin)
	if err != nil {
		return model.Cluster{}, err
	}
	cl := model.Cluster{ID: id, Label: label, Role: role}
	var prog collect.Progress
	err = collect.Collect(ctx, c, &cl, collect.Options{OwnMACs: []string{strings.ToLower(mockpve.DiscoverMAC)}}, &prog)
	return cl, err
}

func guest(t *testing.T, c model.Cluster, id int) model.Guest {
	t.Helper()
	for _, g := range c.Guests {
		if g.VMID == id {
			return g
		}
	}
	t.Fatalf("guest %d not read", id)
	return model.Guest{}
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// A token with no rights stops the read with the rights it lacks.
func TestNoRightsStopsTheRead(t *testing.T) {
	env := mockpve.DRSite()
	env.NoRights = true
	s := mockpve.Start(env)
	defer s.Close()
	_, err := readErr(s, "c9", "DR", model.RoleDR)
	var re *collect.RightsError
	if !errors.As(err, &re) || !has(re.Missing, "Sys.Audit") || !has(re.Missing, "VM.Audit") || !has(re.Missing, "Datastore.Audit") {
		t.Fatalf("want a rights error naming the missing rights, got %v", err)
	}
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

	if len(p.Nodes) != 3 || len(p.Guests) != 72 || p.Ceph == nil || p.Name != "prod-cl" {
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
	for _, f := range []string{"passthrough", "bind_mount", "ceph", "ct_storage", "no_history", "short_history", "template", "self", "virtio_missing", "ha_no_repl", "ha_local"} {
		if !flags[f] {
			t.Errorf("flag %s not found", f)
		}
	}
	if b.Name != "branch01" || b.Version != "8.4.1" || !b.Standalone || p.Standalone {
		t.Errorf("standalone: %q %q %v", b.Name, b.Version, b.Standalone)
	}
	// Discover itself starts unticked; a DR site's guests too.
	if g := guest(t, p, 240); g.Protect || !has(g.Flags, "self") {
		t.Errorf("Discover's own container: protect %v flags %v", g.Protect, g.Flags)
	}
	for _, g := range d.Guests {
		if g.Protect {
			t.Errorf("DR guest %d starts ticked", g.VMID)
		}
	}
	// History counts from creation: the old guest with ID 165 wrote 40 MB/s.
	if g := guest(t, p, 165); g.WriteAvgBps > 1e6 || g.HistoryDays < 1.5 || g.HistoryDays > 2.1 {
		t.Errorf("reused ID 165: %.0f B/s over %.2f days", g.WriteAvgBps, g.HistoryDays)
	}
	if g := guest(t, p, 166); !has(g.Flags, "short_history") || g.WriteAvgBps <= 0 {
		t.Errorf("new guest 166: flags %v rate %.0f", g.Flags, g.WriteAvgBps)
	}
	// Guest agent, Windows and VirtIO.
	if g := guest(t, p, 164); g.Agent != "installed" || !g.Windows || g.VirtIO != "yes" || g.OSName != "Windows Server 2022 Standard" ||
		g.UsedSource != "thick" || !g.NICs[0].Address || g.NICs[0].MAC != "" && g.NICs[0].Model != "virtio" {
		t.Errorf("win-sql: %+v", g)
	}
	if g := guest(t, p, 163); g.VirtIO != "missing" || g.BootBus != "ide" || g.Agent != "not_enabled" || !has(g.Flags, "virtio_missing") {
		t.Errorf("win-legacy: virtio %q bus %q agent %q flags %v", g.VirtIO, g.BootBus, g.Agent, g.Flags)
	}
	if g := guest(t, p, 165); g.Agent != "installed" || g.UsedSource != "guest" || g.UsedBytesEst != 6<<30 {
		t.Errorf("new-web: agent %q used %q %d", g.Agent, g.UsedSource, g.UsedBytesEst)
	}
	if g := guest(t, p, 162); g.Agent != "not_enabled" {
		t.Errorf("old-app agent %q", g.Agent)
	}
	down := 0
	for _, g := range p.Guests {
		if g.Agent == "not_answering" {
			down++
		}
	}
	if down == 0 {
		t.Error("no VM with an agent that does not answer")
	}
	if g := guest(t, b, 101); g.Agent != "not_checked" || g.UsedSource != "estimate" {
		t.Errorf("Proxmox VE 8 agent %q used %q", g.Agent, g.UsedSource)
	}
	// HA rules and HA that cannot move a guest.
	if g := guest(t, p, 170); !has(g.Flags, "ha_no_repl") {
		t.Errorf("ha-zfs flags %v", g.Flags)
	}
	rules := 0
	for _, g := range p.Guests {
		if has(g.HARules, "prefer-pve1") {
			rules++
		}
	}
	if rules == 0 || len(p.HARules) != 1 {
		t.Errorf("HA rules: %d guests, %d rules", rules, len(p.HARules))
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
	for _, both := range []bool{false, true} {
		rep.Clusters[1].Guests[1].Protect = both // dr-files, protected back to production
		// one way: a planned repository; both ways: one that exists on the DR site's NFS
		rep.Answers.RepoState, rep.Answers.RepoStorage = sizing.RepoPlanned, ""
		if both {
			rep.Answers.RepoState, rep.Answers.RepoStorage = sizing.RepoExists, sizing.RepoKey(rep.Clusters[1].ID, "dr-nfs")
			if info := sizing.Repo(rep); info.Found == nil || info.Free != 90e12 {
				t.Fatalf("repository on dr-nfs not found: %+v", info)
			}
		}
		plan := sizing.MakePlan(rep)
		if plan.Both() != both {
			t.Fatalf("both ways: %v", plan.Both())
		}
		for _, lang := range i18n.Langs {
			for _, anon := range []bool{false, true} {
				if both && anon {
					continue
				}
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
					if both {
						name += "-both"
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
	}
	if rep.Clusters[0].Guests[0].Name == "VM 100" {
		t.Fatal("anonymising changed the live data")
	}
}
