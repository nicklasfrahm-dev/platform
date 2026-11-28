# Migrating `alfa` from Ubuntu to Talos Linux

`alfa` (`212.10.106.228` / `172.16.0.254`) is the bare-metal edge router for the home network. It runs Ubuntu 22.04 (Armbian kernel) directly on hardware and hosts, as systemd services on the host OS:

- VLAN trunking and bridging (`netplan`)
- DHCP for the LAN VLANs (`isc-dhcp-server`)
- NAT, firewalling, and port-forwarding (`nftables`)
- BGP peering (`bird2`, ASN `65001`) and L7/L4 load balancing (`haproxy`) for `cph02` — see the dedicated section below; **only `cph02` is actually wired up today**, despite `docs/ipam.md` documenting ASNs for `fw01`/`hel01` too.
- MAAS (DNS + PXE DHCP for VLAN 14) — **out of scope for this migration**, see below.

This document proposes migrating the router/firewall/DHCP role from a hand-maintained Ubuntu host to a Talos Linux node managed the same way as [`clusters/fw01`](../clusters/fw01), and replacing `isc-dhcp-server` with `kubedhcp`, a custom DHCP server built on CoreDHCP's packet-handling engine with a Kubernetes-backed config/lease store.

## Out of scope: MAAS

`alfa` also runs the MAAS snap, which provides its own BIND9 DNS and its own `dhcpd` instance for VLAN 14 (bare-metal provisioning/PXE). Nothing here changes MAAS, VLAN 14, or DNS. MAAS keeps running wherever it runs today until a separate migration is planned.

## Current state

### Interfaces and VLANs (`netplan`)

| Interface  | Role                 | Address          | Notes                                |
| ---------- | -------------------- | ----------------- | ------------------------------------- |
| `enp2s0`   | WAN uplink           | DHCP (`212.10.106.228/21`) | ISP-facing, ignored by most firewall rules |
| `enp3s0`   | LAN trunk            | —                  | Bridge member only                    |
| `br0`      | LAN bridge           | `172.16.0.254/24` | Carries all tagged VLANs below        |
| `vlan0010` | Switches / IPMI      | `10.0.10.254/24`  | id 10                                  |
| `vlan0011` | General LAN          | `10.0.11.254/24`  | id 11                                  |
| `vlan0012` | (reserved)           | `10.0.12.254/24`  | id 12, no static hosts today          |
| `vlan0013` | (reserved)           | `10.0.13.254/24`  | id 13, no static hosts today          |
| `vlan0014` | MAAS provisioning    | `10.0.14.254/24`  | id 14, **MAAS-managed, out of scope** |
| `vlan0015` | (misc hosts)         | `10.0.15.254/24`  | id 15                                  |
| `vlan0020` | `cph02` production   | `10.0.20.254/24`  | id 20                                  |

### DHCP (`isc-dhcp-server`, `/etc/dhcp/dhcpd.conf`)

A single `dhcpd` process (`INTERFACESv4="br0 vlan0010 vlan0011 vlan0012 vlan0013 vlan0015 vlan0020"`) serves `br0` and six of the seven LAN VLANs, with static reservations keyed by MAC for switches, IPMI interfaces, and cluster nodes (e.g. `cph02`'s `deer`/`elk`/`fox` nodes on `vlan0020`). `default-lease-time`/`max-lease-time` are `86400`s, `ddns-update-style none`, `authoritative`. VLAN 14 is handled entirely separately by MAAS's own `dhcpd` instance and is not part of this file.

ISC DHCP has been in maintenance-only mode upstream for several years; ISC itself recommends [Kea](https://www.isc.org/kea/) for new deployments. This plan instead builds `kubedhcp`, a custom server on top of [CoreDHCP](https://github.com/coredhcp/coredhcp)'s engine — see the dedicated section below for why, including a maintenance caveat worth knowing about upfront.

### BGP and load balancing (`bird2`, `haproxy`)

- `bird2` (`/etc/bird/bird.conf`): router ID `10.0.20.254`, local AS `65001`. Exactly **three** BGP neighbors are configured, all `cph02` control-plane nodes at AS `65002` — `alpaca` (`10.0.20.1`), `bison` (`10.0.20.2`), `camel` (`10.0.20.3`) — with aggressive LAN timers (3s connect retry/keepalive, 9s hold) and graceful restart. Import is unrestricted; export is filtered to `net ~ [172.29.0.0/28]` (a /28, not the full /16 that `docs/ipam.md` reserves for the `LoadBalancer` range). **There is no neighbor statement for `fw01` or any `hel01` node** — `fw01`'s own `charts/bgp-loadbalancing` config expects to peer with AS `65001` via its default gateway, but `alfa` isn't listening for it, so that session (if `fw01` even attempts it) doesn't establish today.
- `haproxy` (`/etc/haproxy/haproxy.cfg`): SNI/host-based proxy on `80`/`443`/`6443` (plus a `8404` stats page, matching the `nftables` rule). Every routing rule matches `cph02` hostnames only (`*.nicklasfrahm.dev`, `*cph02.nicklasfrahm.dev`, `kommodity.io`) — HTTP and HTTPS forward (with PROXY protocol v2) to a single Cilium `LoadBalancer` VIP (`172.29.0.1:80`/`:443`), and the Kubernetes API backend hits `alpaca`/`bison`/`camel` directly on `:6443`. Again, nothing here references `fw01` or `hel01`.

In short: today `alfa` is `cph02`'s dedicated router/load-balancer, not a shared one for all three clusters, whatever `docs/ipam.md`'s ASN table or `fw01`'s chart values might suggest. That's worth reconciling independently of this migration.

### Firewall / NAT (`nftables`, `/etc/nftables.conf`)

- `table inet firewall`: default-drop `input`/`forward`, default-accept `output`.
  - Accepts established/related traffic, loopback, ICMP/ICMPv6/IGMP.
  - Accepts `tcp dport {22, 80, 443, 6443}` from anywhere (SSH, HTTP(S), k8s API via the `haproxy` frontend).
  - Accepts BGP (`179`) and HAProxy stats (`8404`) from any interface except the WAN (`enp2s0`).
  - Accepts MAAS TCP/UDP service ports (`53`, `67-69`, `5240-5270`) from any interface except the WAN — MAAS-related, out of scope.
  - `postrouting`: masquerades `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` sources out `enp2s0` (the home network's internet NAT).
  - One DNAT exception forwarding `80/443/6443` to `212.10.106.228` is present but currently empty (no active rule body beyond the match).
- `table ip nat` / `table ip filter`: Docker's own managed chains (`DOCKER`, `DOCKER-USER`, etc.) for the local `docker0` bridge.

## Why Talos

- Immutable, API-driven OS with no SSH/shell — matches the operating model already used for `fw01`, `hel01`, and `cph02` in this repo, instead of a one-off hand-patched Ubuntu box.
- No drift: machine config is declarative and reproducible via `tman` (`cmd/tman`), the same tool already used to generate and apply the other clusters' configs.
- Smaller attack surface for a box that sits directly on the WAN.

## Challenges specific to this host

Talos has no package manager and runs no host-level daemons beyond what's built into the OS — everything that today is a systemd service (`isc-dhcp-server`, `nftables`, bridging/VLANs) has to become either a Talos machine-config feature or a Kubernetes workload.

1. **VLAN trunking without a host bridge.** Talos's machine config supports VLAN sub-interfaces directly on a physical NIC (`machine.network.interfaces[].vlans`). Since only one physical port (`enp3s0`) carries the LAN VLANs today, the `br0` bridge can likely be dropped entirely — attach the VLANs directly to `enp3s0`. Keep a bridge only if a second physical port needs to join the same L2 domain later.
2. **DHCP needs raw access to each VLAN's broadcast domain.** A pod needs an interface on each VLAN to see client `DHCPDISCOVER` broadcasts. Unlike `dhcpd`/Kea, CoreDHCP's plugin chain is configured once per process (its config has a single `server4` block), so it can't natively serve several differently-configured subnets the way `isc-dhcp-server` does today from one process. The natural shape is therefore **one `kubedhcp` pod per VLAN**, each `hostNetwork: true` and bound to just that VLAN's interface via its `listen` directive (e.g. `listen: ['%vlan0011']`), with its own plugin chain (router/netmask/pool) for that subnet. This is a real architectural difference from today's single `dhcpd` process, not just an implementation detail — see the risks section.
3. **NAT/firewall has no direct Talos equivalent.** Talos doesn't expose a way to run a custom host firewall daemon. The idiomatic replacement — already used by `fw01` — is Cilium: egress masquerading out the WAN interface, a `CiliumClusterwideNetworkPolicy`/host firewall for the open ports (`22`, `80`, `443`, `6443`), and the existing [`charts/bgp-loadbalancing`](../charts/bgp-loadbalancing) chart in place of `bird2` for the BGP peering role (ASN `65001`), reusing the same pattern `fw01` already declares and `cph02` already peers with today. Whatever replaces `haproxy`'s SNI routing (Cilium Ingress/Gateway API, or this repo's own [`charts/envoy-gateway`](../charts/envoy-gateway)) should keep routing only `cph02` traffic unless/until `fw01`/`hel01` are deliberately brought into this setup — see the BGP/load-balancing note above. Anything Cilium genuinely can't express (there's nothing LAN-specific left once MAAS/VLAN 14 is excluded) would need a privileged `hostNetwork` pod managing `nft` directly, but that shouldn't be necessary here.

## DHCP: ISC DHCP → `kubedhcp` (built on CoreDHCP)

[CoreDHCP](https://github.com/coredhcp/coredhcp) is a modular, plugin-based DHCP server written in Go (used in the Tinkerbell bare-metal-provisioning ecosystem). It's a much smaller footprint than Kea, and being Go, it fits this repo's existing conventions directly — AGENTS.md already calls for "pluggable components" via a driver/registry pattern, which is exactly how CoreDHCP's plugin chain works, and it can be built and imported like any other Go module in this monorepo instead of operating a second C++ daemon.

**Maintenance caveat:** CoreDHCP's own README still labels it "work in progress," and there's an open upstream issue asking about its maintenance status, even though Debian's packaging shows upstream commits as recent as February 2026. We're accepting this knowingly because the plan below builds a custom plugin anyway rather than depending on CoreDHCP's bundled plugins or community support — the core packet-handling engine is what we're relying on, not upstream feature velocity. If that calculus changes, Kea remains the fallback (see the comparison above).

### `cmd/kubedhcp`: a Kubernetes-backed config and lease store

Rather than a static config file (CoreDHCP's default), this plan adds a new Go binary in this monorepo, `cmd/kubedhcp` (following the same layout as `cmd/tman`), that imports upstream `coredhcp`'s engine plus a purpose-built plugin backed by [`controller-runtime`](https://github.com/kubernetes-sigs/controller-runtime):

- A `controller-runtime` `manager.Manager` owns a cache/informer over the label-selected ConfigMaps described below, giving the plugin a ready-made, well-tested caching client instead of hand-rolled `client-go` informers — plus health, metrics, and leader-election endpoints for free, consistent with how controllers are normally run in this ecosystem. This is a new dependency for the repo (today it uses `client-go`/`apimachinery` directly), but it's a layer on top of those, not a detour.
- The CoreDHCP packet loop itself doesn't fit `controller-runtime`'s reconcile-loop model — a DHCP transaction is a synchronous request/response over UDP, not a level-triggered diff against desired state — so it runs as its own `Runnable`, added to the same manager via `mgr.Add(...)`. Lease ConfigMap writes on each `DISCOVER`/`REQUEST`/`RELEASE` go through the manager's `client.Client` directly from the plugin's handler, as a plain imperative call rather than a `Reconciler`.
- This also sets up a natural seam for a small follow-up `Reconciler` that garbage-collects expired `kind: lease` ConfigMaps on a timer — a genuinely reconcile-shaped task, even though the request-handling path isn't one.

To start simple, as decided, all state lives in **labeled ConfigMaps** in a dedicated namespace, watched via the manager's cache so changes apply without a restart:

- `platform.nicklasfrahm.dev/kind: subnet` — one ConfigMap per VLAN (pool range, router, netmask), replacing each `isc-dhcp-server` `subnet { }` block.
- `platform.nicklasfrahm.dev/kind: reservation` — one ConfigMap per static reservation, replacing each `host { hardware ethernet ...; fixed-address ...; }` block, labeled by VLAN and MAC for easy lookup (`kubectl get cm -l platform.nicklasfrahm.dev/kind=reservation,platform.nicklasfrahm.dev/vlan=0011`).
- `platform.nicklasfrahm.dev/kind: lease` — one ConfigMap per active lease, created/updated/deleted by the plugin itself on every `DISCOVER`/`REQUEST`/`RELEASE`, replacing `/var/lib/dhcp/dhcpd.leases`.

Example, for `vlan0011`:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: subnet-vlan0011
  namespace: kubedhcp
  labels:
    platform.nicklasfrahm.dev/kind: subnet
    platform.nicklasfrahm.dev/vlan: "0011"
data:
  cidr: 10.0.11.0/24
  pool-start: 10.0.11.1
  pool-end: 10.0.11.100
  router: 10.0.11.254
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: reservation-9483c4ba2918
  namespace: kubedhcp
  labels:
    platform.nicklasfrahm.dev/kind: reservation
    platform.nicklasfrahm.dev/vlan: "0011"
    platform.nicklasfrahm.dev/mac: "94-83-c4-ba-29-18"
data:
  hostname: gl-be9300-01
  ip: 10.0.11.110
```

The full reservation list (switches, IPMI interfaces, cluster nodes) lives today in `/etc/dhcp/dhcpd.conf` on `alfa` and should be mechanically translated into ConfigMaps subnet-by-subnet, rather than retyped by hand, to avoid transcription errors.

**Why ConfigMaps, and why that's a deliberate starting point, not the end state:** this keeps everything in one familiar storage primitive for the first version and avoids writing a CRD before the plugin's data model has proven itself. The known tradeoff — flagged explicitly rather than glossed over — is that one ConfigMap per lease means etcd/API write and watch load that scales with DHCP transaction volume (every `DISCOVER`/renewal/`RELEASE`), which is a non-issue at this network's scale but is the reason to graduate `reservation`/`lease` to a dedicated CRD later (schema validation, a `status` subresource, cleaner `kubectl get dhcpleases`) without changing on-the-wire DHCP behavior at all.
- VLAN 14's DHCP (MAAS) is not touched — it keeps running as MAAS's own managed `dhcpd` instance, wherever MAAS ends up living.
- `alfa`'s current `dhcpd.conf` also carries an OMAPI control key used for the MAAS `on commit`/`on expiry`/`on release` notify hooks on VLAN 14. That key is MAAS-specific, out of scope here, and not reused — the new plugin authenticates to the Kubernetes API via its own `ServiceAccount` instead.

## Migration plan

1. **Inventory & freeze** — this document, plus the current `/etc/dhcp/dhcpd.conf`, `/etc/netplan/50-cloud-init.yaml`, and `/etc/nftables.conf` as the source of truth to translate from.
2. **Stand up the Talos cluster definition** under `clusters/<name>` (modeled on `clusters/fw01`), generated/applied with `tman`, with Cilium as CNI and the BGP peering config carried over from `charts/bgp-loadbalancing` (ASN `65001` preserved) so `cph02` — the only cluster actually peering with `alfa` today — keeps peering correctly once cut over. If `fw01`/`hel01` are meant to join this setup too, that's a separate, deliberate decision, not an assumption this migration should make.
3. **Build the `cmd/kubedhcp` binary and `charts/kubedhcp` chart** with the custom Kubernetes-backed plugin and the translated per-VLAN `subnet`/`reservation` ConfigMaps (excluding VLAN 14), and deploy it somewhere it can be validated against real traffic before any cutover (e.g. a spare node or VM on one VLAN) without touching production DHCP.
4. **Cut DHCP over VLAN by VLAN**: shorten `isc-dhcp-server`'s lease time for one VLAN, disable that VLAN's subnet in `dhcpd.conf`, enable the `kubedhcp` pod for it, and watch its logs plus the `kind: lease` ConfigMaps before moving to the next VLAN.
5. **Replace the host OS**: once all LAN VLANs are served by `kubedhcp`, reimage `alfa` as Talos, bring up the VLAN interfaces plus the Cilium host firewall/BGP config from step 2, and verify the `cph02` BGP session (`alpaca`/`bison`/`camel`) re-establishes, and that `haproxy`'s routing behavior is fully replicated, before anything else is considered done.
6. **Decommission** the Ubuntu-specific pieces (`netplan`, `nftables.conf`, `isc-dhcp-server`, related cron/systemd units) only after the Talos node has run clean for a defined soak period.
7. **MAAS stays put.** VLAN 14, MAAS's DNS, and MAAS's own `dhcpd` are not part of this migration and are tracked separately.

## Risks & open questions

- `alfa` is currently the only router/DHCP/BGP box for the entire home network — every cutover step needs a fast rollback path. Keep the existing `dhcpd.conf`/`netplan` config untouched and ready to re-enable until the Talos path has proven itself per VLAN.
- The `hostNetwork: true`, one-pod-per-VLAN `kubedhcp` approach needs to be validated to actually receive L2 broadcast DHCP traffic per VLAN interface on a Talos node before any production cutover — this is the riskiest unknown in the plan and should be prototyped first.
- CoreDHCP itself has thin upstream maintenance bandwidth (see the DHCP section above). This plan leans on its core packet-handling engine rather than its bundled plugins or community support, but a stall in the upstream project (e.g. a breaking Go toolchain/dependency issue with no fix forthcoming) is a real risk to budget for, not just a footnote.
- The custom Kubernetes-backed plugin is new, unreviewed code with no track record, unlike Kea/`isc-dhcp-server`'s years of production use — it needs the same soak-before-cutover discipline as the rest of this plan, including testing failure modes like the Kubernetes API being briefly unreachable from `alfa` itself (the plugin needs a sane fallback, e.g. continuing to serve from its last-known-good in-memory state, rather than refusing all DHCP traffic on an API hiccup).
- Per-lease ConfigMaps mean etcd/API load scales with DHCP transaction volume; fine at this network's size, but worth watching, and the designed-in escape hatch is promoting `reservation`/`lease` to a CRD later without changing DHCP behavior (see the DHCP section above).
- Confirm that nothing on VLAN 14 (MAAS) implicitly depends on the host-level `isc-dhcp-server` or `nftables` rules that this migration removes.
- `docs/ipam.md` reserves ASNs for `fw01` and `hel01` as if they peer with `alfa`, and `fw01`'s own chart config expects to — but `bird2`'s actual config today only peers with `cph02`. This migration should preserve that same scope (don't silently "complete" the `fw01`/`hel01` peering as a side effect) and flag the discrepancy separately rather than resolve it here.
