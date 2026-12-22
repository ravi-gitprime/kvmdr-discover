// Command mockvc serves a simulated vCenter (govmomi vcsim) with VMs that cover
// every case Discover for Migrator reports, for trying it without a lab. It
// prints the address and the test user. Development only: it is not part of
// the container image.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/ravi-gitprime/kvmdr-discover/internal/mockvc"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8989", "address to listen on")
	flag.Parse()
	s, err := mockvc.Start(*addr)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	fmt.Printf("vcenter  %s  user %s  password %s\n", s.URL.Host, mockvc.User, mockvc.Password)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
}
