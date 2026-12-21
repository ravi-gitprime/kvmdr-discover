# KVMDR Discover

KVMDR Discover is a small container for Proxmox VE. It reads your clusters through
read only API tokens, asks a few questions and makes a PDF report that KVMDR uses
to size disaster recovery for you. Nothing is installed on your Proxmox hosts and
nothing leaves the container until you download the PDF.

The report is in English, Japanese or Korean. It covers your nodes, storage, Ceph,
backup and replication jobs, HA, a diagram of how your sites connect, the guests you
choose to protect, 30 days of write history, the guest agent of each VM, the VirtIO
drivers of Windows VMs, the DR storage and bandwidth you need, and whether your DR
site can run the protected guests (memory, placement on nodes, CPU, storage and
networks). When you also protect guests of the DR site, it sizes and checks both
directions. The raw data is attached inside the PDF as `discover-data.json` and
`discover-guests.csv`.

## Install

### Proxmox VE 9.1 and later

1. In Proxmox, select a storage that holds CT templates and open **CT Templates**.
   Use **Pull from OCI Registry** with `ghcr.io/ravi-gitprime/kvmdr-discover:latest`,
   or **Download from URL** with the link to `kvmdr-discover-VERSION-oci.tar` on the
   release page. The **Upload** button cannot take this file: it accepts only
   `.tar.gz`, `.tar.xz` and `.tar.zst` templates. To upload a file, use the classic
   template below, which works on every version.
2. Create a container from it: unprivileged, 1 core, 512 MiB memory, 1 GiB disk, one
   network interface on a bridge that can reach your Proxmox nodes. A static IP
   address is the easiest; DHCP works too.
3. Start it and open its **Console**. It shows the address to open, the access code
   and the certificate fingerprint. Press Enter to show them again.

This image has no operating system files: no shell, no package manager, no login.
Proxmox sets up its network from the host. It does not get DNS settings, so enter
node IP addresses in Discover, not names.

### Proxmox VE 8 and later: classic template

1. Upload `kvmdr-discover-VERSION_amd64.tar.xz` under **CT Templates**.
2. Create an unprivileged container from it with the same sizes as above. The
   password you set is not used: there is no login.
3. Start it and open its **Console** as above.

This template is built from a few Alpine Linux packages (musl, BusyBox for init,
ifupdown-ng for the network) plus Discover. The console shows the Discover banner
instead of a login prompt.

## Make a read only token

On any node of each cluster:

```sh
pveum user token add root@pam discover --privsep 1
pveum acl modify / --tokens 'root@pam!discover' --roles PVEAuditor
```

Copy the token secret Proxmox prints; it is shown once. In Discover, add the cluster
with any node's address, the token ID `root@pam!discover` and the secret, then
compare the certificate fingerprint with **System, Certificates** on that node (or
`pvenode cert info`). Before reading, Discover checks that the token has the
PVEAuditor rights on `/` and says which ones are missing if not. It warns you if the
token has more rights than reading needs.

On Proxmox VE 9, the PVEAuditor role also lets Discover ask each running VM's guest
agent, with read only commands, for its operating system, file system use and
network cards. On Proxmox VE 8 that needs more than read only rights, so Discover
does not ask.

Add your DR site too, as a DR site, so the report can check that it can run the
protected guests. Discover finds its own container among the guests and leaves it
unticked.

When you are done, use **Wipe** in Discover, delete the container, and remove the
token with `pveum user token remove root@pam discover`.

## Security

See [SECURITY.md](SECURITY.md).

## Build

Needs Go 1.24 and Python 3.

```sh
go test -race ./...
build/build.sh 1.0.0        # dist/: the binary, the OCI image and the classic template
```

`go run ./cmd/mockpve` serves three fake clusters for trying Discover without a lab.
`tools/fonts/build.sh` rebuilds the Japanese and Korean font subsets.

## Licence

Apache 2.0, see [LICENSE](LICENSE). Third party parts are listed in
[licenses/README.md](licenses/README.md).
