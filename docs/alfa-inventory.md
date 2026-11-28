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

**No `power_pass` value is stored in MAAS's database for any of the six BMCs** — confirmed directly (`power_parameters ? 'power_pass'` is `false` for every row), not just hidden by a redacted view. Nothing was uploaded to Infisical as a result, since there's no actual password value to store.

This needs a human decision, not a guess:

- If these IPMI boards do have a real, intentionally-set password that simply isn't recorded in MAAS, it needs to be supplied so it can be stored in Infisical (`platform` project, `dev` environment) and re-added to MAAS's BMC config.
- If they're genuinely running with a blank/default IPMI password, that's an open access control gap on `vlan0010` worth closing regardless of this migration.

Let me know which it is (or the actual passwords, if you have them) and I'll push them to Infisical and update MAAS's BMC records accordingly.
