package report

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

func TestAnonymiseLeavesNoNames(t *testing.T) {
	r := &model.Report{
		Clusters: []model.Cluster{{
			ID: "c1", Label: "Payroll site", Name: "acme-prod", Role: model.RoleProduction,
			Nodes:       []model.Node{{Name: "acme-pve1"}, {Name: "acme-pve10"}},
			Storages:    []model.Storage{{Name: "local", Nodes: []string{"acme-pve1", "acme-pve10"}}},
			Guests:      []model.Guest{{ID: "qemu/101", VMID: 101, Type: "qemu", Name: "payroll-db", Node: "acme-pve10", Pool: "hr", Tags: "secret"}},
			BackupJobs:  []model.BackupJob{{ID: "b1", Selection: "pool hr"}},
			Replication: []model.ReplJob{{ID: "101-0", Guest: 101, Target: "acme-pve1"}},
			HA:          []model.HAResource{{SID: "vm:101", Group: "acme-ha"}},
			Warnings:    []string{"qemu 101: node acme-pve10 is offline, details skipped", "payroll-db on acme-pve1 in acme-prod (Payroll site)"},
		}},
		DRTarget: model.DRTarget{Mode: "nodes", Nodes: []string{"c1:acme-pve1"}},
	}
	Anonymise(r)
	b, _ := json.Marshal(r)
	for _, secret := range []string{"acme", "payroll", "Payroll", "hr\"", "secret"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("%q is still in the data: %s", secret, b)
		}
	}
	if r.DRTarget.Nodes[0] != "c1:A1" {
		t.Errorf("DR target node: %q", r.DRTarget.Nodes[0])
	}
	if r.Clusters[0].Guests[0].Node != "A2" {
		t.Errorf("guest node: %q", r.Clusters[0].Guests[0].Node)
	}
}
