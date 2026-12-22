// Command kvmdr-discover is the KVMDR Discover appliance: a small web app that
// reads Proxmox VE clusters through read only API tokens and makes a PDF report.
//
//	kvmdr-discover            serve (the default)
//	kvmdr-discover serve      serve HTTPS on :8442, the only port it opens
//	getty ...                 when started as getty: show the sign in banner on a tty
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/console"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
	"github.com/ravi-gitprime/kvmdr-discover/internal/web"
)

var version = "dev"

// mode is set at build time: "" builds KVMDR Discover, "migrator" builds KVMDR
// Discover for Migrator (-ldflags "-X main.mode=migrator").
var mode = ""

func product() string {
	if mode == web.ModeMigrator {
		return "KVMDR Discover for Migrator"
	}
	return "KVMDR Discover"
}

func main() {
	if filepath.Base(os.Args[0]) == "getty" {
		os.Exit(getty())
	}
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("kvmdr-discover", flag.ExitOnError)
	httpsAddr := fs.String("https", fmt.Sprintf(":%d", web.DefaultPort), "address for the web pages")
	httpAddr := fs.String("http", "", "address that redirects to https (off by default, so only one port is open)")
	uid := fs.Int("uid", 65534, "user to run as after opening the ports, when started as root")
	gid := fs.Int("gid", 65534, "group to run as after opening the ports, when started as root")
	consoleFile := fs.String("console-file", "", "where to leave the access code for the getty banner (classic template only)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	_ = fs.Parse(args)
	if *showVersion {
		fmt.Println(version)
		return
	}
	if err := serve(*httpsAddr, *httpAddr, *consoleFile, *uid, *gid); err != nil {
		log.Printf("kvmdr-discover: %v", err)
		os.Exit(1)
	}
}

func serve(httpsAddr, httpAddr, consoleFile string, uid, gid int) error {
	syscall.Umask(0o077)
	code, err := console.NewCode()
	if err != nil {
		return err
	}
	cert, fp, err := selfSigned()
	if err != nil {
		return err
	}
	tlsLn, err := net.Listen("tcp", httpsAddr)
	if err != nil {
		return err
	}
	var plainLn net.Listener
	if httpAddr != "" {
		if plainLn, err = net.Listen("tcp", httpAddr); err != nil {
			return err
		}
	}
	port := tlsLn.Addr().(*net.TCPAddr).Port
	info := console.Info{Version: version, Code: code, Fingerprint: fp, Port: port, Product: product()}
	if consoleFile != "" {
		// for the getty banner, on the container's memory file system, readable by root only
		if err := console.WriteInfo(consoleFile, info); err != nil {
			log.Printf("console file: %v", err)
		}
	}
	if os.Getuid() == 0 {
		if err := dropPrivileges(uid, gid); err != nil {
			return fmt.Errorf("dropping root: %w", err)
		}
	}

	app := web.New(web.Config{Version: version, AccessCode: code, OwnMACs: ownMACs(), Port: port, Mode: mode})
	srv := &http.Server{
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(discard{}, "", 0), // TLS chatter from scanners does not belong on the console
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		},
	}
	errc := make(chan error, 2)
	go func() { errc <- srv.ServeTLS(tlsLn, "", "") }()
	var redirect *http.Server
	if plainLn != nil {
		redirect = &http.Server{Handler: http.HandlerFunc(toHTTPS(port)), ReadHeaderTimeout: 5 * time.Second, ErrorLog: log.New(discard{}, "", 0)}
		go func() { errc <- redirect.Serve(plainLn) }()
	}

	// The console: as an OCI app container this process is the container's
	// init and its output is the Proxmox console.
	go func() {
		_ = console.Show(os.Stdin, os.Stdout, func() (console.Info, error) { return info, nil })
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGPWR)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-sig:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if redirect != nil {
		_ = redirect.Shutdown(ctx)
	}
	return srv.Shutdown(ctx)
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// toHTTPS sends plain HTTP visitors to the HTTPS address.
func toHTTPS(port int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		host = strings.Trim(host, "[]")
		if host == "" || strings.ContainsAny(host, "/\\@?#% ") {
			http.Error(w, "use https", http.StatusBadRequest)
			return
		}
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		if port != 443 {
			host = fmt.Sprintf("%s:%d", host, port)
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "https://"+host+"/", http.StatusMovedPermanently)
	}
}

// selfSigned makes a fresh certificate in memory at every start. Its fingerprint
// is shown on the console so the browser warning can be checked.
func selfSigned() (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "KVMDR Discover", Organization: []string{"KVMDR"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(397 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"kvmdr-discover"},
		IPAddresses:           console.Addresses(),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pve.FormatFingerprint(sum[:]), nil
}

// dropPrivileges switches every thread to an unprivileged user and stops any
// later gain of privileges.
func dropPrivileges(uid, gid int) error {
	if err := syscall.Setgroups([]int{}); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	if err := syscall.Setuid(uid); err != nil {
		return err
	}
	const prSetNoNewPrivs = 38
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); e != 0 {
		return e
	}
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		return errors.New("still root")
	}
	return nil
}

// getty replaces the login prompt on the container's ttys: there is no login,
// only the banner with the address, the access code and the fingerprint.
func getty() int {
	err := console.Show(os.Stdin, os.Stdout, func() (console.Info, error) {
		return console.ReadInfo(console.InfoPath)
	})
	time.Sleep(time.Second) // init starts us again when the tty closes; do not spin
	if err != nil {
		return 1
	}
	return 0
}

// ownMACs are the MAC addresses of this container, so Discover can find itself
// among the guests it reads and leave itself unticked.
func ownMACs() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || len(i.HardwareAddr) == 0 {
			continue
		}
		out = append(out, strings.ToLower(i.HardwareAddr.String()))
	}
	return out
}
