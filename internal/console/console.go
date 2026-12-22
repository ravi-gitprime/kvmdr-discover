// Package console prints what a person at the Proxmox console needs to sign in:
// the address to open, the access code and the certificate fingerprint.
package console

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
)

// Info is shared between the server and the console program.
type Info struct {
	Version     string `json:"version"`
	Code        string `json:"code"`
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port"`
	Product     string `json:"product,omitempty"` // KVMDR Discover, or KVMDR Discover for Migrator
}

// InfoPath is where the classic template's server leaves Info for the getty
// banner (see build/files/inittab). /run is a memory file system there.
const InfoPath = "/run/kvmdr-discover/console.json"

// codeAlphabet leaves out letters and digits that are easy to mix up (0 O 1 I L).
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// NewCode makes a 12 character access code (about 59 bits), shown in groups of 4.
func NewCode() (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(codeAlphabet)))
	for i := 0; i < 12; i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(codeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// WriteInfo saves Info for the console program, readable by root only.
func WriteInfo(path string, inf Info) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(inf)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadInfo loads Info written by the server.
func ReadInfo(path string) (Info, error) {
	var inf Info
	b, err := os.ReadFile(path)
	if err != nil {
		return inf, err
	}
	err = json.Unmarshal(b, &inf)
	return inf, err
}

// Addresses lists the container's own IP addresses, IPv4 first.
func Addresses() []net.IP {
	var v4, v6 []net.IP
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLoopback() {
				continue
			}
			if ip4 := ipn.IP.To4(); ip4 != nil {
				v4 = append(v4, ip4)
			} else {
				v6 = append(v6, ipn.IP)
			}
		}
	}
	sort.Slice(v4, func(i, j int) bool { return v4[i].String() < v4[j].String() })
	return append(v4, v6...)
}

func urlFor(ip net.IP, port int) string {
	host := ip.String()
	if ip.To4() == nil {
		host = "[" + host + "]"
	}
	if port != 443 && port != 0 {
		host = fmt.Sprintf("%s:%d", host, port)
	}
	return "https://" + host + "/"
}

// Banner is the text shown on the console.
func Banner(inf Info, ips []net.IP) string {
	t := func(k string) string { return i18n.T("en", k) }
	var b strings.Builder
	line := strings.Repeat("=", 64)
	product := inf.Product
	if product == "" {
		product = "KVMDR Discover"
	}
	fmt.Fprintf(&b, "\n %s\n  %s %s\n %s\n\n", line, product, inf.Version, line)
	fmt.Fprintf(&b, "  %s\n", t("console.open"))
	if len(ips) == 0 {
		fmt.Fprintf(&b, "    (%s)\n", t("console.nonet"))
	}
	for _, ip := range ips {
		fmt.Fprintf(&b, "    %s\n", urlFor(ip, inf.Port))
	}
	port := inf.Port
	if port == 0 {
		port = 443
	}
	mig := strings.Contains(product, "Migrator")
	fmt.Fprintf(&b, "\n  %s\n    %s\n    %s\n", t("console.fw"), i18n.F("en", "console.fw_in", port), t("console.fw_out"))
	if mig {
		fmt.Fprintf(&b, "    %s\n", t("m.console.fw_vc"))
	}
	fmt.Fprintf(&b, "\n  %s  %s\n\n", t("console.code"), inf.Code)
	fp := inf.Fingerprint
	fmt.Fprintf(&b, "  %s\n", t("console.fp"))
	if len(fp) > 48 {
		fmt.Fprintf(&b, "    %s\n    %s\n", fp[:47], fp[48:])
	} else {
		fmt.Fprintf(&b, "    %s\n", fp)
	}
	note := t("console.note")
	if mig {
		note = t("m.console.note")
	}
	fmt.Fprintf(&b, "\n  %s\n  %s\n\n", note, t("console.enter"))
	return b.String()
}

func addrKey(ips []net.IP) string {
	var s []string
	for _, ip := range ips {
		s = append(s, ip.String())
	}
	return strings.Join(s, ",")
}

// Show prints the banner on out, again when Enter is pressed on in, and again when
// the container's addresses change (an address from DHCP can arrive after start).
// get returns the current Info. It returns when in is closed.
func Show(in io.Reader, out io.Writer, get func() (Info, error)) error {
	enter := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		r := bufio.NewReader(in)
		for {
			if _, err := r.ReadString('\n'); err != nil {
				done <- err
				return
			}
			enter <- struct{}{}
		}
	}()
	var last string
	print := func() {
		inf, err := get()
		if err != nil {
			fmt.Fprintf(out, "\r\n  KVMDR Discover is starting...\r\n")
			last = ""
			return
		}
		ips := Addresses()
		last = addrKey(ips)
		// clear the screen, then the banner with CRLF line ends for a raw tty
		fmt.Fprint(out, "\033[2J\033[H"+strings.ReplaceAll(Banner(inf, ips), "\n", "\r\n"))
	}
	print()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-enter:
			print()
		case <-tick.C:
			if _, err := get(); err == nil && (last == "" || addrKey(Addresses()) != last) {
				print()
			}
		case err := <-done:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}
