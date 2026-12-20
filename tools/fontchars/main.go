// Command fontchars prints every character Discover itself writes in one
// language, so the bold CJK fonts can be cut down to just those.
package main

import (
	"fmt"
	"os"
	"sort"

	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: fontchars ja|ko")
		os.Exit(2)
	}
	seen := map[rune]bool{}
	for _, v := range i18n.Table(os.Args[1]) {
		for _, r := range v {
			seen[r] = true
		}
	}
	var rs []rune
	for r := range seen {
		rs = append(rs, r)
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i] < rs[j] })
	fmt.Print(string(rs))
}
