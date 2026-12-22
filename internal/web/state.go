package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/collect"
	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
	"github.com/ravi-gitprime/kvmdr-discover/internal/pve"
)

// Status of a cluster entry.
const (
	stReading = "reading"
	stDone    = "done"
	stFailed  = "failed"
)

// cluster is one cluster the user added. Endpoint and token ID are shown in the
// pages only; the token secret is never stored here.
type cluster struct {
	ID       string
	Label    string
	Role     string
	Endpoint string
	TokenID  string
	Pin      []byte
	Status   string
	ErrKey   string
	ErrArg   string
	Prog     *collect.Progress
	Data     *model.Cluster
	cancel   context.CancelFunc
}

// pending holds a connection between "check" and "trust". It is the only place
// a token secret is kept outside a running read, and it expires after 10 minutes.
type pending struct {
	Label, Role, Endpoint, TokenID string
	secret                         string
	Cert                           pve.CertInfo
	Again                          string // cluster ID when reading a cluster again
	Kind                           string // "" for a Proxmox token, "vc" for a vCenter user
	created                        time.Time
}

type choice struct {
	Protect bool
	Tier    int
	Group   string
}

// State is everything Discover knows. It lives in memory only.
type State struct {
	mu       sync.Mutex
	clusters []*cluster
	pending  map[string]*pending
	answers  model.Answers
	target   model.DRTarget
	basis    string
	repLang  string
	anon     bool
	choices  map[string]choice // cluster ID + "/" + guest ID

	// Discover for Migrator
	sources []*source
	mset    model.MigSettings
	include map[string]bool // source ID + "/" + VM ID
}

func newState() *State {
	return &State{pending: map[string]*pending{}, choices: map[string]choice{}, basis: "used", target: model.DRTarget{Mode: "cluster"},
		include: map[string]bool{}, mset: model.MigSettings{LinkMbps: 1000, SyncMinutes: 60}}
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (s *State) find(id string) *cluster {
	for _, c := range s.clusters {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// sweep drops pending connections older than 10 minutes. Call with the lock held.
func (s *State) sweep() {
	for k, p := range s.pending {
		if time.Since(p.created) > 10*time.Minute {
			p.secret = ""
			delete(s.pending, k)
		}
	}
}

// applyChoices sets protect, tier and group on a freshly read cluster.
func (s *State) applyChoices(c *cluster) {
	if c.Data == nil {
		return
	}
	for i := range c.Data.Guests {
		g := &c.Data.Guests[i]
		if ch, ok := s.choices[c.ID+"/"+g.ID]; ok && !g.Template {
			g.Protect, g.Tier, g.Group = ch.Protect, ch.Tier, ch.Group
			continue
		}
		// The DR site's own guests start unticked: ticking one protects it back to
		// production. Discover's own container starts unticked too.
		g.Protect = !g.Template && c.Role == model.RoleProduction && !hasFlag(g, "self")
		if g.Tier == 0 {
			g.Tier = 2
		}
	}
}

// duplicateOf finds an already read cluster that is the same as c.
func (s *State) duplicateOf(c *cluster) *cluster {
	for _, o := range s.clusters {
		if o == c || o.Status != stDone || o.Data == nil || c.Data == nil {
			continue
		}
		if o.Endpoint == c.Endpoint { // host and port: one address can forward several ports
			return o
		}
		if c.Data.Quorate == nil || o.Data.Quorate == nil || o.Data.Name != c.Data.Name {
			continue // standalone hosts share default names, so only the address counts for them
		}
		nodes := map[string]bool{}
		for _, n := range o.Data.Nodes {
			nodes[n.Name] = true
		}
		for _, n := range c.Data.Nodes {
			if nodes[n.Name] {
				return o
			}
		}
	}
	return nil
}

// snapshot builds the report data from the state. Call with the lock held.
func (s *State) snapshot() *model.Report {
	r := &model.Report{Answers: s.answers, DRTarget: s.target, SizingBasis: s.basis, Anonymised: s.anon}
	r.Answers.Compliance = append([]string(nil), s.answers.Compliance...)
	r.Answers.CurrentTools = append([]string(nil), s.answers.CurrentTools...)
	r.DRTarget.Nodes = append([]string(nil), s.target.Nodes...)
	for _, c := range s.clusters {
		if c.Status != stDone || c.Data == nil {
			continue
		}
		cp := *c.Data
		cp.ID, cp.Label, cp.Role = c.ID, c.Label, c.Role
		cp.Guests = append([]model.Guest(nil), c.Data.Guests...)
		r.Clusters = append(r.Clusters, cp)
	}
	return r
}

// todo lists what is missing before a report can be made, as i18n keys.
func (s *State) todo() []string {
	var out []string
	var prod, reading, dr bool
	for _, c := range s.clusters {
		if c.Status == stReading {
			reading = true
		}
		if c.Status == stDone && c.Role == model.RoleProduction {
			prod = true
		}
		if c.Status == stDone && c.Role == model.RoleDR {
			dr = true
		}
	}
	if !prod {
		out = append(out, "r.todo_cluster")
	}
	if reading {
		out = append(out, "r.todo_reading")
	}
	protected := false
	for _, c := range s.clusters {
		if c.Status != stDone || c.Data == nil {
			continue
		}
		for _, g := range c.Data.Guests {
			if g.Protect && !g.Template {
				protected = true
			}
		}
	}
	if prod && !protected {
		out = append(out, "r.todo_guests")
	}
	if strings.TrimSpace(s.answers.Company) == "" || strings.TrimSpace(s.answers.Email) == "" {
		out = append(out, "r.todo_company")
	}
	switch s.target.Mode {
	case "cluster":
		if !dr {
			out = append(out, "r.todo_dr")
		}
	case "nodes":
		if len(s.target.Nodes) == 0 {
			out = append(out, "r.todo_nodes")
		}
	}
	return out
}

// prodNodes lists the nodes of production clusters as "clusterID:node" with labels.
func (s *State) prodNodes() []nodeOpt {
	var out []nodeOpt
	for _, c := range s.clusters {
		if c.Status != stDone || c.Data == nil || c.Role != model.RoleProduction {
			continue
		}
		for _, n := range c.Data.Nodes {
			out = append(out, nodeOpt{Key: c.ID + ":" + n.Name, Label: c.Label + " / " + n.Name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

type nodeOpt struct {
	Key, Label string
	On         bool
}

// wipe forgets everything.
func (s *State) wipe() {
	for _, c := range s.clusters {
		if c.cancel != nil {
			c.cancel()
		}
	}
	for _, c := range s.sources {
		if c.cancel != nil {
			c.cancel()
		}
	}
	for _, p := range s.pending {
		p.secret = ""
	}
	n := newState()
	s.sources, s.mset, s.include = nil, n.mset, n.include
	s.clusters, s.pending, s.answers, s.target, s.basis, s.repLang, s.anon, s.choices =
		nil, n.pending, n.answers, n.target, n.basis, "", false, n.choices
}

func hasFlag(g *model.Guest, f string) bool {
	for _, x := range g.Flags {
		if x == f {
			return true
		}
	}
	return false
}
