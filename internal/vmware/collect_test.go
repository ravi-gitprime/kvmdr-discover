package vmware

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"os"
	"testing"

	"github.com/vmware/govmomi/simulator"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

func TestCollectSimulator(t *testing.T) {
	m := simulator.VPX()
	m.Datacenter, m.Cluster, m.Host, m.ClusterHost, m.Machine = 1, 2, 1, 3, 3
	defer m.Remove()
	if err := m.Create(); err != nil {
		t.Fatal(err)
	}
	m.Service.TLS = new(tls.Config)
	s := m.Service.NewServer()
	defer s.Close()
	sum := sha256.Sum256(s.Certificate().Raw)
	ctx := context.Background()
	c, err := Dial(ctx, s.URL.Host, "user", "pass", sum[:])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var vc model.VCenter
	if err := Collect(ctx, c, &vc, &Progress{}); err != nil {
		t.Fatal(err)
	}
	if len(vc.VMs) == 0 || len(vc.Hosts) == 0 || len(vc.Datastores) == 0 {
		t.Fatalf("empty read: %d vms %d hosts %d ds", len(vc.VMs), len(vc.Hosts), len(vc.Datastores))
	}
	if os.Getenv("DUMP") != "" {
		b, _ := json.MarshalIndent(vc, "", " ")
		os.WriteFile(os.Getenv("DUMP"), b, 0o644)
	}
}

func TestWrongPinRefused(t *testing.T) {
	m := simulator.VPX()
	defer m.Remove()
	if err := m.Create(); err != nil {
		t.Fatal(err)
	}
	m.Service.TLS = new(tls.Config)
	s := m.Service.NewServer()
	defer s.Close()
	bad := make([]byte, 32)
	if _, err := Dial(context.Background(), s.URL.Host, "user", "pass", bad); err == nil {
		t.Fatal("a wrong certificate pin was accepted")
	}
}

func TestOnlyReadsAllowed(t *testing.T) {
	for _, m := range []string{"PowerOffVM_Task", "CreateSnapshot_Task", "ReconfigVM_Task", "QueryChangedDiskAreas", "Destroy_Task"} {
		if MethodAllowed(m) {
			t.Errorf("%s must not be allowed", m)
		}
	}
}
