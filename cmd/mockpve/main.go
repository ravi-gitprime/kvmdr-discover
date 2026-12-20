// Command mockpve serves fake Proxmox VE clusters for trying Discover without a
// lab. It prints each cluster's address and test token. Development only: it is
// not part of the container image.
package main

import (
	"fmt"
	"os"
	"os/signal"

	"github.com/ravi-gitprime/kvmdr-discover/internal/mockpve"
)

func main() {
	for _, e := range []struct {
		name string
		env  mockpve.Env
	}{{"production", mockpve.Production()}, {"dr", mockpve.DRSite()}, {"standalone-pve8", mockpve.Standalone8()}} {
		s := mockpve.Start(e.env)
		defer s.Close()
		fmt.Printf("%-16s %s  %s  %s\n", e.name, s.Endpoint(), s.TokenID(), s.Secret())
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
}
