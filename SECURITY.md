# Security of KVMDR Discover

Discover runs inside your network, holds Proxmox API tokens for a short time and
makes a report about your platform. This is how it protects all three.

## It cannot change your clusters

* Use a token with the **PVEAuditor** role only. Discover reads its own rights and
  warns you on the page and in the report if the token can do more.
* Every request Discover can send is an HTTP GET. The client refuses any other
  method before it reaches the network, whatever rights the token has.
* Discover talks only to the Proxmox addresses you enter. It ignores proxy settings,
  follows no redirects and makes no other outbound connections. There is no update
  check and no telemetry.

## Tokens

* The token secret is held in memory only while a cluster is read, and dropped when
  the read ends. Reading a cluster again asks for it again.
* Secrets are never written to disk, logged, shown on a page or put in the report.
* The Proxmox certificate is pinned: you compare its SHA-256 fingerprint before the
  first read, and any other certificate is refused after that.

## The web pages

* HTTPS only, on one port, TCP 8442, with TLS 1.2 or later and a new certificate made
  in memory at every start. Its fingerprint is on the console so you can check the
  browser warning. No other port is open.
* Sign in with the 12 character access code shown on the console (about 59 bits).
  Five wrong codes a minute from one address, or twenty in total, are refused.
* Session cookies are `HttpOnly`, `Secure` and `SameSite=Strict`, end after 8 idle
  hours, and are stored as hashes. Every form carries a token, and requests a
  browser marks as cross site are refused.
* A strict Content Security Policy: scripts and styles only from Discover itself,
  no inline code, no framing. Requests are size limited.

## The container

* The process opens its ports as root, then switches to the `nobody` user with no
  extra groups and `no_new_privs` set.
* All data is kept in memory. **Wipe** clears it and signs everyone out; stopping the
  container clears it too.
* No shell, package manager, SSH or login in the OCI image. The classic template for
  Proxmox VE 8 adds only BusyBox, musl and ifupdown-ng from Alpine Linux, pinned by
  hash, and shows the Discover banner instead of a login prompt.
* Builds are reproducible: the same source gives the same files.

## The report

* The report and its attachments carry no IP addresses, token IDs or secrets.
* **Hide names** replaces guest, node, cluster and pool names before the PDF is made.

## Reporting a problem

Email sales@kvmdr.ai.
