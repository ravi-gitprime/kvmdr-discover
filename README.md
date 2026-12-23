# KVMDR Discover for Proxmox

![AI assisted](https://img.shields.io/badge/AI%20assisted-Claude%20%7C%20OpenAI-555)

**KVMDR Discover for Proxmox is read only. It gathers information for DR sizing and planning, and
changes nothing in your clusters.**

KVMDR Discover for Proxmox is a small container for Proxmox VE. It reads your clusters through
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
3. Start it and open its **Console**. It shows the address to open, the firewall
   rules, the access code and the certificate fingerprint. Press Enter to show them
   again.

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

## Firewall

Discover opens one port, for its web pages over HTTPS. Ask your security team for:

* your browser to the Discover container: TCP 8442
* the Discover container to each Proxmox node: TCP 8006, or the port you set for
  Proxmox

The address to open is `https://` followed by the container's address and `:8442`,
as the console shows it.

## Make a read only token

Each site gets its own token name: `discoverprod` for production and `discoverdr`
for the DR site. The first command removes a token left from an earlier run, if
there is one, so the token and its secret are always new.

On any node of the production cluster:

```sh
pveum user token remove root@pam discoverprod 2>/dev/null
pveum user token add root@pam discoverprod --privsep 1
pveum acl modify / --tokens 'root@pam!discoverprod' --roles PVEAuditor
```

On any node of the DR site:

```sh
pveum user token remove root@pam discoverdr 2>/dev/null
pveum user token add root@pam discoverdr --privsep 1
pveum acl modify / --tokens 'root@pam!discoverdr' --roles PVEAuditor
```

Copy the token secret Proxmox prints; it is shown once. In Discover, add the cluster
with any node's address, the token ID (`root@pam!discoverprod` or
`root@pam!discoverdr`) and the secret, then compare the certificate fingerprint with
**System, Certificates** on that node (or `pvenode cert info`). Before reading, Discover checks that the token has the
PVEAuditor rights on `/` and says which ones are missing if not. It warns you if the
token has more rights than reading needs.

On Proxmox VE 9, the PVEAuditor role also lets Discover ask each running VM's guest
agent, with read only commands, for its operating system, file system use and
network cards. On Proxmox VE 8 that needs more than read only rights, so Discover
does not ask.

Add your DR site too, as a DR site, so the report can check that it can run the
protected guests. Discover finds its own container among the guests and leaves it
unticked.

For the KVMDR repository, choose **Exists now** to pick the storage it lives on from
those Discover found (NFS, iSCSI, ZFS over iSCSI, shared LVM or a shared directory);
the report then uses that storage's real type and free space. Choose **Planned, or
not attached to Proxmox** to type them in.

When you are done, use **Wipe** in Discover, delete the container, and remove the
tokens: `pveum user token remove root@pam discoverprod` on production and
`pveum user token remove root@pam discoverdr` at the DR site.

## Terms of use

To sign in you agree to these terms. Discover also shows them at `/terms`, in
English, Japanese and Korean.

1. **Read only.** Discover gathers information from your Proxmox VE clusters for DR
   sizing and planning. It changes nothing in them.
2. **Your tokens.** You choose what it reads and create its read only tokens. Remove
   them when you finish.
3. **Your data.** What Discover reads stays in this container's memory until you
   wipe it or stop the container. It leaves only in the report you download. It
   reaches KVMDR or a partner only if you send it. KVMDR handles it under its
   privacy notice at kvmdr.ai.
4. **Estimates.** The report is an estimate, based on what Proxmox reports and your
   answers. It does not guarantee sizing, performance or recovery times.
5. **As is.** Discover is provided as is, without warranty, under the Apache License
   2.0. These terms take away none of the rights that licence gives you.
6. **Liability.** As far as the law allows, KVMDR AI Limited is not liable for loss
   arising from using Discover or the report.
7. **Law.** The laws of England and Wales apply.

KVMDR AI Limited, company 17289429. Version 1, December 2026.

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

## How it was built

KVMDR Discover for Proxmox was built with AI coding assistants, Claude and OpenAI among them.
The flow, the idea and parts of the core code are by Ravikumar Krishnan. The code
is open here, so you can read it and check that it only reads your clusters.

## Licence

Apache 2.0, see [LICENSE](LICENSE). Third party parts are listed in
[licenses/README.md](licenses/README.md).
