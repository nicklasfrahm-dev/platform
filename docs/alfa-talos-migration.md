# Migrating `alfa` from Ubuntu to Talos Linux

`alfa` (`212.10.106.228` / `172.16.0.254`) is the bare-metal edge router for the home network. It runs Ubuntu 22.04 (Armbian kernel) directly on hardware and hosts, as systemd services on the host OS:

- VLAN trunking and bridging (`netplan`)
- DHCP for the LAN VLANs (`isc-dhcp-server`)
- NAT, firewalling, and port-forwarding (`nftables`)
- BGP peering with `fw01`/`cph02`/`hel01` for `LoadBalancer` IP advertisement (see [`docs/ipam.md`](./ipam.md), ASN `65001`)
- MAAS (DNS + PXE DHCP for VLAN 14) — **out of scope for this migration**, see below.

This document proposes migrating the router/firewall/DHCP role from a hand-maintained Ubuntu host to a Talos Linux node managed the same way as [`clusters/fw01`](../clusters/fw01), and replacing `isc-dhcp-server` with Kea.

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

ISC DHCP has been in maintenance-only mode upstream for several years; ISC itself recommends [Kea](https://www.isc.org/kea/) for new deployments.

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
2. **DHCP needs raw access to each VLAN's broadcast domain.** A pod needs an interface on each VLAN to see client `DHCPDISCOVER` broadcasts. The simplest option, and the one that mirrors today's design most closely, is a single Kea pod with `hostNetwork: true` listening on all the VLAN interfaces at once (Kea natively supports multiple `interfaces-config` entries in one process, just like `dhcpd` does today). Per-VLAN pods via Multus + macvlan/ipvlan secondary interfaces are a possible future hardening step (e.g. for HA across multiple nodes) but add real complexity and aren't needed for a first migration.
3. **NAT/firewall has no direct Talos equivalent.** Talos doesn't expose a way to run a custom host firewall daemon. The idiomatic replacement — already used by `fw01` — is Cilium: egress masquerading out the WAN interface, a `CiliumClusterwideNetworkPolicy`/host firewall for the open ports (`22`, `80`, `443`, `6443`), and the existing [`charts/bgp-loadbalancing`](../charts/bgp-loadbalancing) chart for the BGP peering role (ASN `65001`), reusing the same pattern `cph02`/`hel01` already peer with. Anything Cilium genuinely can't express (there's nothing LAN-specific left once MAAS/VLAN 14 is excluded) would need a privileged `hostNetwork` pod managing `nft` directly, but that shouldn't be necessary here.

## DHCP: ISC DHCP → Kea

Kea is ISC's own successor to `isc-dhcp-server`: JSON configuration, a REST control-agent API, and high-availability hooks, with active upstream support.

Proposed shape:

- A new `charts/kea` Helm chart (following this repo's existing pattern of one chart per workload), templating a `kea-dhcp4` `Deployment` with `hostNetwork: true` and a ConfigMap holding the Kea JSON config.
- Each current `isc-dhcp-server` `subnet { }` block becomes a Kea `subnet4` entry; each `host { hardware ethernet ...; fixed-address ...; }` reservation becomes a Kea `reservations` entry keyed by `hw-address`. Example, for `vlan0011`:

  ```json
  {
    "subnet": "10.0.11.0/24",
    "id": 11,
    "pools": [{ "pool": "10.0.11.1 - 10.0.11.100" }],
    "option-data": [
      { "name": "routers", "data": "10.0.11.254" }
    ],
    "reservations": [
      { "hw-address": "94:83:c4:ba:29:18", "ip-address": "10.0.11.110" },
      { "hw-address": "32:de:fa:97:71:4f", "ip-address": "10.0.11.102" }
    ]
  }
  ```

  The full reservation list (switches, IPMI interfaces, cluster nodes) lives today in `/etc/dhcp/dhcpd.conf` on `alfa` and should be mechanically translated subnet-by-subnet rather than retyped by hand, to avoid transcription errors.
- Lease storage starts on Kea's `memfile` backend (parity with the current `/var/lib/dhcp/dhcpd.leases`); a MySQL/PostgreSQL backend (this repo already has [`charts/cnpg-operator`](../charts/cnpg-operator)) is a natural follow-up if/when Kea runs HA across more than one node.
- VLAN 14's DHCP (MAAS) is not touched — it keeps running as MAAS's own managed `dhcpd` instance, wherever MAAS ends up living.
- `alfa`'s current `dhcpd.conf` also carries an OMAPI control key used for the MAAS `on commit`/`on expiry`/`on release` notify hooks on VLAN 14. That key is MAAS-specific and out of scope here; Kea's own control-agent uses its own independent credentials and should not reuse it.

## Migration plan

1. **Inventory & freeze** — this document, plus the current `/etc/dhcp/dhcpd.conf`, `/etc/netplan/50-cloud-init.yaml`, and `/etc/nftables.conf` as the source of truth to translate from.
2. **Stand up the Talos cluster definition** under `clusters/<name>` (modeled on `clusters/fw01`), generated/applied with `tman`, with Cilium as CNI and the BGP peering config carried over from `charts/bgp-loadbalancing` (ASN `65001` preserved) so `fw01`/`cph02`/`hel01` keep peering correctly once cut over.
3. **Build `charts/kea`** with the translated per-VLAN `subnet4` config (excluding VLAN 14), and deploy it somewhere it can be validated against real traffic before any cutover (e.g. a spare node or VM on one VLAN) without touching production DHCP.
4. **Cut DHCP over VLAN by VLAN**: shorten `isc-dhcp-server`'s lease time for one VLAN, disable that VLAN's subnet in `dhcpd.conf`, enable the Kea listener for it, and watch `kea-dhcp4` logs/leases before moving to the next VLAN.
5. **Replace the host OS**: once all LAN VLANs are served by Kea, reimage `alfa` as Talos, bring up the VLAN interfaces plus the Cilium host firewall/BGP config from step 2, and verify BGP sessions with `fw01`/`cph02`/`hel01` re-establish before anything else is considered done.
6. **Decommission** the Ubuntu-specific pieces (`netplan`, `nftables.conf`, `isc-dhcp-server`, related cron/systemd units) only after the Talos node has run clean for a defined soak period.
7. **MAAS stays put.** VLAN 14, MAAS's DNS, and MAAS's own `dhcpd` are not part of this migration and are tracked separately.

## Risks & open questions

- `alfa` is currently the only router/DHCP/BGP box for the entire home network — every cutover step needs a fast rollback path. Keep the existing `dhcpd.conf`/`netplan` config untouched and ready to re-enable until the Talos path has proven itself per VLAN.
- The `hostNetwork: true` Kea approach needs to be validated to actually receive L2 broadcast DHCP traffic per VLAN interface on a Talos node before any production cutover — this is the riskiest unknown in the plan and should be prototyped first.
- Confirm that nothing on VLAN 14 (MAAS) implicitly depends on the host-level `isc-dhcp-server` or `nftables` rules that this migration removes.
