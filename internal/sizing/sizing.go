// Package sizing applies the KVMDR DR storage calculator (kvmdr.ai/storage-calculator.html)
// to the data Discover collected, and checks whether the DR site can run the guests.
package sizing

import (
	"math"
	"sort"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

const (
	RetentionDays = 30   // fixed in KVMDR
	SnapFactor    = 0.25 // DR and simulation snapshots hold about 25% of the equivalent deltas
	MaxMonthly    = 24
	MaxYearly     = 10
	GB            = 1e9
)

// Storage is the calculator's breakdown, in bytes.
type Storage struct {
	Data      float64 `json:"data"`  // protected data
	Daily     float64 `json:"daily"` // bytes changed per day
	Replica   float64 `json:"replica"`
	DRSnap    float64 `json:"dr_snap"`
	Sim       float64 `json:"simulation"`
	SimSnap   float64 `json:"simulation_snap"`
	Base      float64 `json:"base"`
	Journal   float64 `json:"journal"`
	Archive   float64 `json:"archive"`
	Target    float64 `json:"target"`     // DR storage: replica, snapshots, simulation
	Share     float64 `json:"repository"` // repository: base copy, journal, archive
	Overhead  float64 `json:"overhead"`
	Total     float64 `json:"total"`
	AvgMbps   float64 `json:"avg_mbps"`   // the daily change pushed across 24 hours
	ChangePct float64 `json:"change_pct"` // daily change as a percent of protected data
	Ratio     float64 `json:"ratio"`      // total divided by protected data
}

// Calculate is the same arithmetic as the online calculator, fed with totals.
func Calculate(data, daily float64, monthly, yearly int) Storage {
	if monthly > MaxMonthly {
		monthly = MaxMonthly
	}
	if yearly > MaxYearly {
		yearly = MaxYearly
	}
	if monthly < 0 {
		monthly = 0
	}
	if yearly < 0 {
		yearly = 0
	}
	r := float64(RetentionDays)
	s := Storage{Data: data, Daily: daily}
	s.Replica = data
	s.DRSnap = daily * 2 * r * SnapFactor
	s.Sim = data
	s.SimSnap = daily * 7 * SnapFactor
	s.Base = data
	s.Journal = daily * 2 * r
	monthPt := math.Min(data, daily*30*SnapFactor)
	yearPt := math.Min(data, daily*365*SnapFactor)
	if monthly+yearly > 0 {
		s.Archive = data + monthPt*float64(monthly) + yearPt*float64(yearly)
	}
	s.Target = s.Replica + s.DRSnap + s.Sim + s.SimSnap
	s.Share = s.Base + s.Journal + s.Archive
	s.Overhead = (s.Target + s.Share) * 0.01
	s.Total = s.Target + s.Share + s.Overhead
	if s.Total > 0 {
		s.AvgMbps = (daily / GB) * 8000 / 86400
	}
	if data > 0 {
		s.ChangePct = daily / data * 100
		s.Ratio = s.Total / data
	}
	return s
}

// Workload sums what the customer chose to protect.
type Workload struct {
	Guests      int            `json:"guests"`
	VMs         int            `json:"vms"`
	Containers  int            `json:"containers"`
	Used        float64        `json:"used"`
	Provisioned float64        `json:"provisioned"`
	Daily       float64        `json:"daily"`
	VCPUs       int            `json:"vcpus"`
	Mem         float64        `json:"mem"`
	PeakBps     float64        `json:"peak_bps"`     // busiest half hour, summed over clusters
	SumPeakBps  float64        `json:"sum_peak_bps"` // every guest's own peak added up (worst case)
	ByTier      map[int]int    `json:"by_tier"`
	Flagged     map[string]int `json:"flagged"`
}

// Protected returns the guests marked for protection, with their cluster.
func Protected(r *model.Report) []GuestRef {
	var out []GuestRef
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		if c.Role != model.RoleProduction {
			continue
		}
		for gi := range c.Guests {
			g := &c.Guests[gi]
			if g.Protect && !g.Template {
				out = append(out, GuestRef{Cluster: c, Guest: g})
			}
		}
	}
	return out
}

type GuestRef struct {
	Cluster *model.Cluster
	Guest   *model.Guest
}

// Sum adds up the protected guests.
func Sum(r *model.Report) Workload {
	w := Workload{ByTier: map[int]int{}, Flagged: map[string]int{}}
	prot := Protected(r)
	inProt := map[*model.Guest]bool{}
	for _, p := range prot {
		g := p.Guest
		inProt[g] = true
		w.Guests++
		if g.Type == "lxc" {
			w.Containers++
		} else {
			w.VMs++
		}
		w.Used += float64(g.UsedBytesEst)
		w.Provisioned += float64(g.ProvisionedBytes)
		w.Daily += g.DailyWriteBytes()
		w.VCPUs += g.VCPUs
		w.Mem += float64(g.MemBytes)
		w.SumPeakBps += g.WritePeakBps
		w.ByTier[g.Tier]++
		for _, f := range g.Flags {
			w.Flagged[f]++
		}
	}
	// The cluster peak series covers every guest; scale it to the protected share
	// of writes so unprotected guests do not inflate the bandwidth.
	for ci := range r.Clusters {
		c := &r.Clusters[ci]
		if c.Role != model.RoleProduction {
			continue
		}
		var all, prot float64
		for gi := range c.Guests {
			g := &c.Guests[gi]
			all += g.WritePeakBps
			if inProt[g] {
				prot += g.WritePeakBps
			}
		}
		var top float64
		for _, p := range c.WritePeakSeries {
			if p.V > top {
				top = p.V
			}
		}
		if all > 0 {
			w.PeakBps += top * prot / all
		}
	}
	return w
}

// Basis picks used or provisioned bytes as the protected data figure.
func (w Workload) Basis(basis string) float64 {
	if basis == "provisioned" || w.Used <= 0 {
		return w.Provisioned
	}
	return w.Used
}

// SyncHours is how long the first full copy takes over a link of mbps at 80% efficiency.
func SyncHours(data, mbps float64) float64 {
	if mbps <= 0 {
		return 0
	}
	bits := data * 8
	return bits / (mbps * 1e6 * 0.8) / 3600
}

// Mbps converts bytes per second to megabits per second.
func Mbps(bps float64) float64 { return bps * 8 / 1e6 }

// TopGuests returns up to n protected guests ordered by key, largest first.
func TopGuests(r *model.Report, n int, key func(*model.Guest) float64) []GuestRef {
	prot := Protected(r)
	sort.SliceStable(prot, func(i, j int) bool { return key(prot[i].Guest) > key(prot[j].Guest) })
	if len(prot) > n {
		prot = prot[:n]
	}
	return prot
}
