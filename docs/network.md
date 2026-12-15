# Network

The `alfa` router (`prd-cph01.nicklasfrahm.dev`) connects the lab to the internet and routes between its networks. It serves DHCP for every network below with ISC dhcpd; the config lives in [`deploy/config/dhcpd.conf`](../deploy/config/dhcpd.conf) and must be kept in sync with `/etc/dhcp/dhcpd.conf` on the router.

![Network topology](./img/network.excalidraw.png)

The diagram is an Excalidraw PNG with the scene embedded. To edit it, open `docs/img/network.excalidraw.png` with the Excalidraw VS Code extension, or in [excalidraw.com](https://excalidraw.com) via _Open_. When exporting from excalidraw.com, enable _Embed scene_ so the PNG stays editable.

## Links

| From                 | To                     | VLANs                                          |
| -------------------- | ---------------------- | ---------------------------------------------- |
| `alfa` `enp2s0`      | Internet               | WAN                                            |
| `alfa` `enp3s0`      | `gs308e-0001` port 8   | VLAN 1 untagged (`br0`), VLAN 11 and 20 tagged |
| `gs308e-0001` port 1 | `gs308epp-0001` port 8 | VLAN 1 untagged, VLAN 11 and 20 tagged         |

VLAN 1 must be untagged on both port 8s. Otherwise the switches' own DHCP requests reach `alfa` tagged and never match their `br0` reservations.

The tagged VLANs are the ones that carried traffic on `enp3s0` in a 20 s capture on 2026-12-15. VLANs 10, 12, 13 and 15 were idle, so it is unknown whether the switch ports carry them.

## VLANs

Every VLAN is routed by `alfa`, which is the gateway at `.254` in each subnet.

| VLAN | Interface  | CIDR            | Dynamic range | On `enp3s0` |
| ---- | ---------- | --------------- | ------------- | ----------- |
| 1    | `br0`      | `172.16.0.0/24` | `.240`–`.250` | Untagged    |
| 10   | `vlan0010` | `10.0.10.0/24`  | `.1`–`.100`   | Idle        |
| 11   | `vlan0011` | `10.0.11.0/24`  | `.1`–`.100`   | Tagged      |
| 12   | `vlan0012` | `10.0.12.0/24`  | `.1`–`.100`   | Idle        |
| 13   | `vlan0013` | `10.0.13.0/24`  | `.1`–`.100`   | Idle        |
| 15   | `vlan0015` | `10.0.15.0/24`  | `.1`–`.100`   | Idle        |
| 20   | `vlan0020` | `10.0.20.0/24`  | `.240`–`.250` | Tagged      |

### VLAN 1: switch management (`br0`)

| IP             | Host            |
| -------------- | --------------- |
| `172.16.0.1`   | `gs308e-0001`   |
| `172.16.0.2`   | `gs308epp-0001` |
| `172.16.0.200` | `november`      |

### VLAN 10: switches and IPMI (`vlan0010`)

| IP            | Host             |
| ------------- | ---------------- |
| `10.0.10.101` | `distswitch00`   |
| `10.0.10.102` | `apple-ipmi`     |
| `10.0.10.103` | `amber-ipmi`     |
| `10.0.10.104` | `coral-ipmi`     |
| `10.0.10.105` | `denim-ipmi`     |
| `10.0.10.106` | `emerald-ipmi`   |
| `10.0.10.107` | `blue-ipmi`      |
| `10.0.10.241` | `switchlegacy01` |

### VLAN 11 (`vlan0011`)

| IP            | Host           |
| ------------- | -------------- |
| `10.0.11.103` | `rockpix`      |
| `10.0.11.104` | `seeedrpi4`    |
| `10.0.11.110` | `gl-be9300-01` |

### VLANs 12, 13 and 15 (`vlan0012`, `vlan0013`, `vlan0015`)

No reservations.

### VLAN 20: production (`vlan0020`)

| IP            | Host             |
| ------------- | ---------------- |
| `10.0.20.1`   | `nuc-0001`       |
| `10.0.20.2`   | `nuc-0002`       |
| `10.0.20.3`   | `nuc-0003`       |
| `10.0.20.4`   | `deer`           |
| `10.0.20.5`   | `raspi5-0001`    |
| `10.0.20.6`   | `raspi4b-0001`   |
| `10.0.20.7`   | `raspi4b-0002`   |
| `10.0.20.8`   | `odroidc4-0001`  |
| `10.0.20.9`   | `odroidc4-0002`  |
| `10.0.20.10`  | `nanopir5s-0001` |
| `10.0.20.11`  | `nanopir5s-0002` |
| `10.0.20.50`  | `zebra`          |
| `10.0.20.231` | `sg108e-01`      |

See [IPAM](./ipam.md) for the cluster address ranges and ASNs.
