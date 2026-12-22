#!/usr/bin/env python3
"""Packs KVMDR Discover for Proxmox VE.

  dist/kvmdr-discover-VERSION-oci.tar      OCI image for Proxmox VE 9.1 and later
                                            (upload as a CT template, or pull from ghcr.io)
  dist/kvmdr-discover-VERSION_amd64.tar.xz classic container template for Proxmox VE 8 and 9.0

Both are built from the static binary only, with fixed owners and times, so the
same inputs give the same files. The classic template adds pinned Alpine Linux
packages (busybox, musl, ifupdown-ng) for init and networking; their hashes are
in build/alpine.lock and are checked before use.

Discover for Migrator is packed the same way with --name kvmdr-discover-migrator;
inside the container the program is still /usr/bin/kvmdr-discover.

Usage: build.py --version 1.0.0 --binary dist/kvmdr-discover [--name kvmdr-discover] [--out dist] [--print-hashes]
"""
import argparse
import gzip
import hashlib
import io
import json
import lzma
import os
import sys
import tarfile
import time
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
MIRROR = "https://dl-cdn.alpinelinux.org/alpine"


def epoch():
    return int(os.environ.get("SOURCE_DATE_EPOCH", "1767225600"))  # 1 Jan 2026 unless set


class Tree:
    """An in memory file tree, written out as a tar with root ownership."""

    def __init__(self):
        self.entries = {}  # path -> (TarInfo, data or None)

    def _info(self, path, kind, mode):
        ti = tarfile.TarInfo(path)
        ti.type, ti.mode, ti.uid, ti.gid, ti.uname, ti.gname, ti.mtime = kind, mode, 0, 0, "root", "root", epoch()
        return ti

    def _parents(self, path):
        parts = path.split("/")[:-1]
        for i in range(1, len(parts) + 1):
            d = "/".join(parts[:i])
            if d and d not in self.entries:
                self.dir(d)

    def dir(self, path, mode=0o755):
        path = clean(path)
        self._parents(path)
        self.entries[path] = (self._info(path, tarfile.DIRTYPE, mode), None)

    def file(self, path, data, mode=0o644):
        path = clean(path)
        self._parents(path)
        ti = self._info(path, tarfile.REGTYPE, mode)
        ti.size = len(data)
        self.entries[path] = (ti, data)

    def link(self, path, target):
        """Adds a symlink. Absolute targets are made relative, so no link points
        outside the tree wherever it is unpacked."""
        path = clean(path)
        self._parents(path)
        if target.startswith("/"):
            target = os.path.relpath(clean(target), os.path.dirname(path) or ".")
        ti = self._info(path, tarfile.SYMTYPE, 0o777)
        ti.linkname = target
        self.entries[path] = (ti, None)

    def remove(self, prefix):
        for p in [p for p in self.entries if p == prefix or p.startswith(prefix + "/")]:
            del self.entries[p]

    def tar(self):
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode="w", format=tarfile.PAX_FORMAT) as t:
            for path in sorted(self.entries):
                ti, data = self.entries[path]
                t.addfile(ti, io.BytesIO(data) if data is not None else None)
        return buf.getvalue()


def clean(path):
    path = path.strip("/")
    if not path or path.startswith("..") or "/../" in "/" + path + "/":
        raise ValueError("unsafe path: %r" % path)
    return path


def read(path):
    with open(path, "rb") as f:
        return f.read()


def licenses(tree, prefix):
    tree.file(prefix + "/LICENSE", read(os.path.join(ROOT, "LICENSE")))
    for name in sorted(os.listdir(os.path.join(ROOT, "licenses"))):
        tree.file(prefix + "/" + name, read(os.path.join(ROOT, "licenses", name)))


# ---------- Alpine packages ----------

def load_lock():
    branch, pkgs = None, []
    for line in open(os.path.join(HERE, "alpine.lock")):
        line = line.split("#", 1)[0].split()
        if not line:
            continue
        if line[0] == "branch":
            branch = line[1]
        else:
            pkgs.append((line[0], line[1], line[2]))
    return branch, pkgs


def fetch(branch, name, version, want, cache):
    fn = "%s-%s.apk" % (name, version)
    path = os.path.join(cache, fn)
    if not os.path.exists(path):
        os.makedirs(cache, exist_ok=True)
        url = "%s/%s/main/x86_64/%s" % (MIRROR, branch, fn)
        with urllib.request.urlopen(url, timeout=120) as r:
            data = r.read()
        with open(path + ".part", "wb") as f:
            f.write(data)
        os.replace(path + ".part", path)
    data = read(path)
    got = hashlib.sha256(data).hexdigest()
    if want != "-" and got != want:
        raise SystemExit("%s: sha256 is %s, alpine.lock has %s" % (fn, got, want))
    return data, got


SKIP = ("etc/securetty", "etc/logrotate.d", "etc/busybox-paths.d")


def member(name):
    """A package member's path without a leading ./ or /. The package's own
    control files (.PKGINFO, .SIGN.*, .post-install and so on) keep their dot."""
    if name.startswith("./"):
        name = name[2:]
    return name.lstrip("/")


def add_apk(tree, data):
    """Adds the files of one .apk (three gzip members of tar) to the tree,
    leaving out the package's control files."""
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz", ignore_zeros=True) as t:
        for m in t:
            name = member(m.name)
            if not name or name.startswith(".") or name.startswith(SKIP):
                continue
            if m.isdir():
                tree.dir(name, m.mode & 0o7777)
            elif m.isreg():
                tree.file(name, t.extractfile(m).read(), m.mode & 0o7777)
            elif m.issym():
                tree.link(name, m.linkname)
            else:
                raise SystemExit("unexpected entry %s in package" % m.name)


def applets(data):
    """Lists busybox applet paths from the busybox package."""
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz", ignore_zeros=True) as t:
        for m in t:
            if member(m.name) == "etc/busybox-paths.d/busybox":
                return [l.strip() for l in t.extractfile(m).read().decode().splitlines() if l.strip()]
    raise SystemExit("busybox applet list not found")


PRODUCTS = {
    "kvmdr-discover": ("KVMDR Discover",
                       "Reads Proxmox VE clusters through read only API tokens and makes a DR sizing report for KVMDR."),
    "kvmdr-discover-migrator": ("KVMDR Discover for Migrator",
                                "Reads vCenter and Proxmox VE through read only accounts and makes a VMware to Proxmox migration readiness report for KVMDR Migrator."),
}


def classic(binary, version, out, cache, print_hashes, product="kvmdr-discover"):
    branch, pkgs = load_lock()
    tree = Tree()
    for d, mode in [("bin", 0o755), ("dev", 0o755), ("etc", 0o755), ("etc/network", 0o755), ("lib", 0o755), ("proc", 0o555),
                    ("root", 0o700), ("run", 0o755), ("sbin", 0o755), ("sys", 0o555), ("tmp", 0o1777), ("usr/bin", 0o755),
                    ("usr/sbin", 0o755), ("var/empty", 0o555), ("var/log", 0o755)]:
        tree.dir(d, mode)
    tree.link("var/run", "../run")
    busybox = None
    for name, ver, want in pkgs:
        data, got = fetch(branch, name, ver, want, cache)
        if print_hashes:
            print(name, ver, got)
        add_apk(tree, data)
        if name == "busybox":
            busybox = data
    for path in applets(busybox):
        path = clean(path)
        if path not in tree.entries:
            tree.link(path, "/bin/busybox")
    files = os.path.join(HERE, "files")
    tree.file("etc/inittab", read(os.path.join(files, "inittab")))
    tree.file("etc/network/interfaces", read(os.path.join(files, "interfaces")))
    tree.file("etc/passwd", read(os.path.join(files, "passwd")))
    tree.file("etc/group", read(os.path.join(files, "group")))
    tree.file("etc/shadow", read(os.path.join(files, "shadow")), 0o600)
    tree.file("etc/hostname", read(os.path.join(files, "hostname")))
    tree.file("etc/hosts", read(os.path.join(files, "hosts")))
    tree.file("usr/bin/kvmdr-discover", read(binary), 0o755)
    tree.link("sbin/getty", "/usr/bin/kvmdr-discover")  # the banner replaces the login prompt
    licenses(tree, "usr/share/licenses/kvmdr-discover")
    tree.file("usr/share/licenses/alpine/GPL-2.0.txt", read(os.path.join(files, "GPL-2.0.txt")))
    tree.file("usr/share/licenses/alpine/README", (
        "This template contains these Alpine Linux %s packages, unchanged:\n%s\n"
        "BusyBox is under the GNU General Public License version 2. Its source, and the\n"
        "source of the other packages, is published with each KVMDR Discover release and\n"
        "in Alpine's aports repository (https://gitlab.alpinelinux.org/alpine/aports).\n"
        % (branch, "".join("  %s %s\n" % (n, v) for n, v, _ in pkgs))).encode())
    raw = tree.tar()
    path = os.path.join(out, "%s-%s_amd64.tar.xz" % (product, version))
    with open(path, "wb") as f:
        f.write(lzma.compress(raw, preset=9 | lzma.PRESET_EXTREME))
    return path


# ---------- OCI image ----------

def sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def oci(binary, version, out, name="kvmdr-discover"):
    title, description = PRODUCTS[name]
    tree = Tree()
    for d, mode in [("dev", 0o755), ("etc", 0o755), ("proc", 0o555), ("run", 0o755), ("sys", 0o555), ("tmp", 0o1777)]:
        tree.dir(d, mode)
    files = os.path.join(HERE, "files")
    tree.file("etc/passwd", read(os.path.join(files, "passwd")))
    tree.file("etc/group", read(os.path.join(files, "group")))
    tree.file("usr/bin/kvmdr-discover", read(binary), 0o755)
    licenses(tree, "usr/share/licenses/kvmdr-discover")
    layer = tree.tar()
    gz = io.BytesIO()
    with gzip.GzipFile(fileobj=gz, mode="wb", compresslevel=9, mtime=0) as g:
        g.write(layer)
    layer_gz = gz.getvalue()

    created = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(epoch()))
    labels = {
        "org.opencontainers.image.title": title,
        "org.opencontainers.image.description": description,
        "org.opencontainers.image.version": version,
        "org.opencontainers.image.vendor": "KVMDR AI Limited",
        "org.opencontainers.image.url": "https://kvmdr.ai",
        "org.opencontainers.image.source": "https://github.com/ravi-gitprime/kvmdr-discover",
        "org.opencontainers.image.licenses": "Apache-2.0 AND OFL-1.1",
    }
    config = json.dumps({
        "architecture": "amd64", "os": "linux", "created": created,
        "config": {"Entrypoint": ["/usr/bin/kvmdr-discover"], "Cmd": ["serve"], "Env": ["PATH=/usr/bin"],
                   "StopSignal": "SIGTERM", "ExposedPorts": {"8442/tcp": {}}, "Labels": labels},
        "rootfs": {"type": "layers", "diff_ids": [sha(layer)]},
        "history": [{"created": created, "created_by": "build/build.py"}],
    }, sort_keys=True, separators=(",", ":")).encode()
    manifest = json.dumps({
        "schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": {"mediaType": "application/vnd.oci.image.config.v1+json", "digest": sha(config), "size": len(config)},
        "layers": [{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": sha(layer_gz), "size": len(layer_gz)}],
        "annotations": {"org.opencontainers.image.version": version, "org.opencontainers.image.created": created},
    }, sort_keys=True, separators=(",", ":")).encode()
    index = json.dumps({
        "schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
        "manifests": [{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": sha(manifest), "size": len(manifest),
                       "platform": {"architecture": "amd64", "os": "linux"},
                       "annotations": {"org.opencontainers.image.ref.name": version}}],
    }, sort_keys=True, separators=(",", ":")).encode()

    # The layout must have "oci-layout", "index.json" and "blobs/" at the top, without "./".
    img = Tree()
    img.file("oci-layout", b'{"imageLayoutVersion":"1.0.0"}')
    img.file("index.json", index)
    for blob in (config, manifest, layer_gz):
        img.file("blobs/sha256/" + hashlib.sha256(blob).hexdigest(), blob)
    path = os.path.join(out, "%s-%s-oci.tar" % (name, version))
    with open(path, "wb") as f:
        f.write(img.tar())
    return path


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--version", required=True)
    ap.add_argument("--binary", required=True)
    ap.add_argument("--out", default=os.path.join(ROOT, "dist"))
    ap.add_argument("--cache", default=os.path.join(HERE, ".cache"))
    ap.add_argument("--print-hashes", action="store_true", help="print the sha256 of each Alpine package")
    ap.add_argument("--only", choices=["oci", "classic"])
    ap.add_argument("--name", default="kvmdr-discover", choices=sorted(PRODUCTS))
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    done = []
    if a.only in (None, "oci"):
        done.append(oci(a.binary, a.version, a.out, a.name))
    if a.only in (None, "classic"):
        done.append(classic(a.binary, a.version, a.out, a.cache, a.print_hashes, a.name))
    for p in done:
        print("%10d  %s  %s" % (os.path.getsize(p), hashlib.sha256(read(p)).hexdigest(), p))


if __name__ == "__main__":
    sys.exit(main())
