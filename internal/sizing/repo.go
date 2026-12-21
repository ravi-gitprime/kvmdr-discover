package sizing

import (
	"sort"
	"strings"

	"github.com/ravi-gitprime/kvmdr-discover/internal/model"
)

// The KVMDR repository is either a storage that already exists and that Discover read
// from a cluster, or one the customer told us about: planned, or not attached to
// Proxmox, so Discover cannot see it.
const (
	RepoExists  = "exists"
	RepoPlanned = "planned"
)

// RepoChoice is a storage that can hold the repository: NFS, iSCSI, ZFS over iSCSI,
// or a shared LVM or directory storage.
type RepoChoice struct {
	Key          string // cluster ID and storage name
	ClusterID    string
	ClusterLabel string
	Role         string
	Storage      string
	Type         string  // the Proxmox storage type
	Free         float64 // bytes; -1 when Proxmox does not report a size
}

// RepoKey names a storage of a cluster in the answers.
func RepoKey(clusterID, storage string) string { return clusterID + "/" + storage }

func repoCapable(s model.Storage) bool {
	switch s.Type {
	case "nfs", "iscsi", "iscsidirect", "zfs":
		return true
	case "lvm", "dir":
		return s.Shared
	}
	return false
}

// RepoChoices lists the storages that can hold the repository, DR site first.
func RepoChoices(r *model.Report) []RepoChoice {
	var out []RepoChoice
	seen := map[string]bool{}
	for _, role := range []string{model.RoleDR, model.RoleProduction} {
		for ci := range r.Clusters {
			c := &r.Clusters[ci]
			if c.Role != role {
				continue
			}
			var list []RepoChoice
			for _, s := range c.Storages {
				key := RepoKey(c.ID, s.Name)
				if !repoCapable(s) || seen[key] {
					continue
				}
				seen[key] = true
				free := -1.0
				if s.Total > 0 {
					free = 0
					if s.Total > s.Used {
						free = float64(s.Total - s.Used)
					}
				}
				list = append(list, RepoChoice{Key: key, ClusterID: c.ID, ClusterLabel: c.Label, Role: c.Role,
					Storage: s.Name, Type: s.Type, Free: free})
			}
			sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Storage) < strings.ToLower(list[j].Storage) })
			out = append(out, list...)
		}
	}
	return out
}

// RepoInfo is the repository as the report shows it.
type RepoInfo struct {
	State string // RepoExists, RepoPlanned, or "" when not answered
	// Found is the storage Discover read, when the repository exists now.
	Found *RepoChoice
	// Kind is what the customer chose for a planned repository: nfs, iscsi, fc or unsure.
	Kind string
	// Free is the free space in bytes, or -1 when not known.
	Free float64
}

// Repo works out the repository from the answers and what Discover read. A storage
// chosen earlier that a later read no longer finds counts as not answered.
func Repo(r *model.Report) RepoInfo {
	a := r.Answers
	info := RepoInfo{Free: -1}
	switch a.RepoState {
	case RepoExists:
		for _, c := range RepoChoices(r) {
			if c.Key == a.RepoStorage {
				c := c
				info.State, info.Found, info.Free = RepoExists, &c, c.Free
				return info
			}
		}
		return info
	case RepoPlanned, "":
		if a.RepoState == "" && a.Repository == "" && a.RepoFreeTB <= 0 {
			return info
		}
		info.State, info.Kind = RepoPlanned, a.Repository
		if a.RepoFreeTB > 0 {
			info.Free = a.RepoFreeTB * 1e12
		}
	}
	return info
}
