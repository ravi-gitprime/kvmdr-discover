package console

import (
	"net"
	"strings"
	"testing"
)

func TestBannerPortAndFirewall(t *testing.T) {
	b := Banner(Info{Version: "1.0.2", Code: "ABCD EFGH JKMN", Fingerprint: "AA:BB", Port: 8442},
		[]net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("2001:db8::10")})
	for _, want := range []string{"https://192.0.2.10:8442/", "https://[2001:db8::10]:8442/", "Firewall rules:",
		"Your browser to this container: TCP 8442", "This container to each Proxmox node: TCP 8006", "ABCD EFGH JKMN"} {
		if !strings.Contains(b, want) {
			t.Fatalf("banner lacks %q:\n%s", want, b)
		}
	}
}
