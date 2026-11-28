# `alfa` / MAAS Hardware Inventory

Snapshot of the physical machines MAAS currently manages (`maasserver_node` where `node_type = 0`, joined against `maasserver_bmc` for power/BMC data), pulled directly from MAAS's internal database via `maas-test-db.psql` on `alfa`. PXE/boot-interface MACs come from MAAS; BMC MACs come from the static DHCP reservations on `vlan0010` (`/etc/dhcp/dhcpd.conf`) since MAAS's `bmc` table stores the BMC's IP but not its MAC.

| Host      | PXE/boot interface MAC | BMC IP        | BMC MAC             | Power driver | BMC user | Privilege |
| --------- | ----------------------- | ------------- | -------------------- | ------------ | -------- | --------- |
| `apple`   | `00:0e:b6:39:c9:21`      | `10.0.10.102` | `00:0e:b6:39:c9:24`  | `LAN_2_0`    | `maas`   | `ADMIN`   |
| `amber`   | `cc:46:d6:58:9d:d4`      | `10.0.10.103` | `cc:46:d6:58:9d:ce`  | `LAN_2_0`    | `maas`   | `ADMIN`   |
| `blue`    | `e4:aa:5d:41:bf:9e`      | `10.0.10.107` | `e4:aa:5d:41:bf:98`  | `LAN_2_0`    | `maas`   | `ADMIN`   |
| `coral`   | `ec:b1:d7:74:27:7c`      | `10.0.10.104` | `ec:b1:d7:80:3e:86`  | `LAN_2_0`    | `maas`   | `ADMIN`   |
| `denim`   | `ec:b1:d7:74:17:c0`      | `10.0.10.105` | `ec:b1:d7:80:4e:ca`  | `LAN_2_0`    | `maas`   | `ADMIN`   |
| `emerald` | `ec:b1:d7:74:77:54`      | `10.0.10.106` | `ec:b1:d7:80:3e:ea`  | `LAN_2_0`    | `maas`   | `ADMIN`   |

All six BMCs use IPMI (`LAN_2_0`, cipher suite 3, EFI boot) with `power_user: maas`.

## BMC passwords

The BMC passwords aren't in the `power_parameters` column shown above — recent MAAS versions store secrets separately, in `maasserver_secret` (path `bmc/<bmc_id>/power-parameters`), not inline on the `maasserver_bmc` row. All six passwords were found there and have been uploaded to Infisical:

- Project: `platform`
- Environment: `Development` (`dev`)
- Path: `/bmc`
- Secrets: `AMBER_POWER_PASS`, `APPLE_POWER_PASS`, `BLUE_POWER_PASS`, `CORAL_POWER_PASS`, `DENIM_POWER_PASS`, `EMERALD_POWER_PASS`, plus a single shared `POWER_USER` (`maas` — the same IPMI username on all six BMCs, so it isn't duplicated per host)

The values themselves are intentionally not reproduced here or anywhere else in this repo.
