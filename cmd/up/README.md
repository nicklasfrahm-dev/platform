# up

`up` is the monolithic control plane of the platform. It serves a JSON API at
`/api/v1/` and a web interface at `/app/`.

## Installation

Install the latest stable release of the client to `~/.local/bin` on Linux or
macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/nicklasfrahm-dev/platform/main/cmd/up/install.sh | bash
```

Set `UP_INSTALL_DIR` to install it elsewhere. Afterwards, upgrade to the
latest stable release with:

```bash
up upgrade
```

After the upgrade, up shows the features and bug fixes of every release since
the replaced version. `up upgrade --dry-run` shows them without installing
anything.

While every command runs, up checks for a newer stable release in the
background for at most a second and recommends `up upgrade` after the command
if there is one, even if the command failed or only printed its help. The check
is skipped silently if the release cannot be found in time, and not run by
`up serve`, `up upgrade` or shell completions.

Releases are cut for the whole repository, but only the ones that changed up
carry its binaries, `up-<os>-<arch>` for `linux` and `darwin` on `amd64` and
`arm64` ([`release.yaml`](../../.github/workflows/release.yaml)). `up upgrade`
verifies them against the SHA-256 digest that GitHub reports for each binary.

To install the client from your checkout instead, run:

```bash
make install
```

## Usage

`up` runs in client mode by default. `up serve` runs the control plane, which
is configured with the [environment variables](#configuration) below. The
container image runs `up serve` unless other arguments are given.

### Client

The client only needs the URL of a server. It pulls everything else from the
server's [client configuration](#client-configuration) and stores it in
`$XDG_CONFIG_HOME/up/config.yaml`, such as `~/.config/up/config.yaml`, or in
the file given with `--config`.

| Command                           | Description                                             |
| --------------------------------- | ------------------------------------------------------- |
| `up version`                      | Print the version of the client.                        |
| `up upgrade`                      | Upgrade to the latest stable release.                   |
| `up upgrade --dry-run`            | Show what changed in the latest release.                |
| `up config add`                   | Add a server and pull its configuration.                |
| `up config use <name>`            | Switch to another server.                               |
| `up config list`                  | List the servers and mark the one in use.               |
| `up login [name]`                 | Sign in to a server, the one in use by default.         |
| `up logout [name]`                | Delete the stored credentials of a server.              |
| `up whoami [name]`                | Show who a server authenticates you as.                 |
| `up secret ...`                   | Manage the [secrets](#secrets) of a service.            |
| `up task create ...`              | Create a [task](#architecture), such as a chart release. |
| `up task status <id>`             | Show the phase and pull request of a task.              |
| `up talos gen <name>`             | Generate the Talos configs of a cluster.                |
| `up talos apply <name>`           | Apply the Talos configs of a cluster to its nodes.      |
| `up cluster list`                 | List the clusters of the server in use.                 |
| `up cluster kubeconfig <cluster>` | Add the kubeconfig of a cluster, or of `all`, to yours. |
| `up cluster import <cluster>`     | Import the Talos secret bundle of a cluster, once.      |
| `up cluster rollout <cluster>`    | Generate and apply the Talos configs of a cluster.      |

`up config add` prompts for the URL of the server in a terminal UI, unless
`--server` is given, and names the server after the host and port of its
origin, such as `up.nicklasfrahm.dev` or `localhost:8080`, unless `--name` is
given. The port is left out if it is the default of the scheme. The pulled configuration is shown and must be accepted before it is
saved, as a server could tell the client to run a command with `Exec`
authentication. `--auto-accept` skips the review to run headless:

```bash
up config add --server https://up.nicklasfrahm.dev --name prd --auto-accept
```

The first server that is added is used right away. Adding a server with the
name of an existing one replaces it, which also pulls its configuration again.
Server names may only contain letters, digits, dots, dashes, underscores,
colons and brackets.

`up login` signs in as the server's configuration says and checks that the
server accepts the token with `GET /api/v1/whoami`, which also tells who the
server authenticated the client as. `up whoami` shows that identity again:
name, email address, subject, groups and when the token expires.

- **OIDC:** The browser opens to sign in with the issuer, using the
  authorization code flow with PKCE as a public client. The issuer redirects
  back to `oidc.redirectURL`, where the client listens on the loopback
  interface (RFC 8252); the URL is also printed in case no browser opens. The
  ID token and a refresh token (`offline_access`) are stored in
  `credentials/<name>.json` next to the client configuration, readable only by
  the user, and the ID token is refreshed shortly before it expires. If the
  stored credentials are still accepted, no browser opens; `up logout` deletes
  them to sign in again.
- **Exec:** The command runs without a shell and prints the token, which is
  not stored, as the command runs for every request.

`up cluster list` lists the clusters with their Kubernetes API endpoint,
number of nodes, pinned Kubernetes and Talos versions and whether they have
OIDC authentication, which `up cluster kubeconfig` needs.

`up cluster kubeconfig <cluster>` adds the kubeconfig of a cluster to the
kubeconfig of `kubectl`, which is `$KUBECONFIG` or `~/.kube/config` unless
`--kubeconfig` is given, and switches to its context `oidc@<cluster>`.
`up cluster kubeconfig all` adds the kubeconfigs of all clusters with OIDC
authentication without switching the context. Entries of the same name are
replaced, others are kept. `up cluster auth` still works as an alias. The
kubeconfigs sign in with OIDC using
[kubelogin](https://github.com/int128/kubelogin) and contain no secrets. They
are built from the `certificateAuthority` and `oidc` of the cluster's
`meta.yaml`, served by `GET /api/v1/clusters/<cluster>/kubeconfig` and can also
be viewed and downloaded as `<cluster>.yaml` on the cluster page.

### Talos

`up talos` manages the Talos clusters in [`clusters/`](../../clusters) with
the Talos Go library, without `talosctl`, run from the root of the repository
or with `--cluster-home` pointing to the directory of the clusters. A cluster
is named `<environment>-<location>`, such as `prd-cph02`, after its directory
in `deploy/clusters`, and its directory and the `name` in its `meta.yaml` must
match. A cluster directory contains:

- `meta.yaml`: The name, endpoint and domain of the cluster, the pinned
  `talosVersion` and `kubernetesVersion`, and its pools of nodes, each with a
  role of `controlplane` or `worker`.
- `patches/`: Config patches, applied by the prefix of their name: `00-*` to
  all nodes, `10-role-cp*` to the control plane, `10-role-worker*` to the
  workers and `20-pool-<pool>.yaml` to a pool.
- `secrets.yaml`: The secret bundle, generated by `up talos gen` if it is
  missing.

`up talos gen <name>` generates the config of every pool to
`gen/<pool>.yaml`, labelling its nodes with `platform.nicklasfrahm.dev/pool`,
and the `talosconfig` to the cluster directory. The configs are the same as
those of `talosctl gen config` and `talosctl machineconfig patch` with their
defaults, in the version of the Talos library in `go.mod`. `up talos apply <name>` sets
the hostname of every node in the config of its pool and applies it, falling
back to maintenance mode for new nodes. With `--reboot`, every node is
rebooted and must be ready in Kubernetes, using the current context of the
kubeconfig, before the next one is applied. Failed nodes do not stop the
others.

### Network switches

`up network switch` discovers and configures Netgear smart switches on the
network of a local interface, ported from
[`netadm`](https://github.com/nicklasfrahm/netadm). The protocols live in
[`pkg/netswitch`](../../pkg/netswitch): NSDP, the Netgear Switch Discovery
Protocol, reads and writes the configuration of the switches, while UPnP only
discovers the switches whose firmware dropped NSDP, such as the GS308EPP V2.

- `up network switch interfaces` lists the interfaces that are up and have an
  IPv4 address, which the other commands take as `--interface`.
- `up network switch scan [-i <interface>]` lists the switches found via NSDP
  and UPnP on the interface, or on every listed interface in parallel. On
  Linux, the NSDP sockets are bound to their interface, so that the broadcasts
  leave through it instead of the interface of the default route.
- `up network switch keys` lists the configuration keys and whether they are
  writable.
- `up network switch get <device> <key>...` reads keys of the switch with the
  IP or MAC address `<device>`, or of every switch with `all`. With
  `-p <password>`, the reads of a single switch are authenticated like
  writes, with the encrypted password as the first record.
- `up network switch set <device> <key>=<value>... -p <password>` writes keys
  of a switch with the password of its web interface. Three invalid passwords
  in a row lock the switch for 30 minutes.
- Without `-i`, `get` and `set` first locate a single switch with an
  unauthenticated read of its MAC address through every interface in
  parallel, and then read or write only through the interface it responds on,
  so that writes and authenticated reads are never sent twice. `get all` reads
  through every interface and merges the switches.
- `up network switch poe status|on|off <device> [<port>...] -p <password>`
  shows or switches the PoE of the ports of a Netgear Plus PoE switch, such as
  the GS308EPP, through its web interface at the IP address or hostname
  `<device>`, as its firmware V2 dropped NSDP. As the switch may only allow a
  single web session and does not reliably end one on logout, the commands
  reuse the session of a stored switch and only log in again once the switch
  expired it; for an address, they log in and out again. Every change re-reads
  the settings first and checks that the switch applied it.

`up network switch add <name> --address <address> [-i <interface>]` stores a
switch in the client configuration and prompts for its password, or reads it
from stdin, so that it never shows up in the shell history. The password is
stored in `credentials/switches/<name>.json` next to the configuration, which
only the user may read. `get`, `set` and `poe` then take `<name>` in the place
of the address and use the stored interface and password unless `--interface`
or `--password` are given. With a stored password, `get` authenticates its
reads, so a wrong one counts towards the lockout of the switch.
`up network switch list` lists the stored switches and
`up network switch remove <name>` removes one with its password. The session
of the web interface of a stored switch is stored with its password, and
`up network switch logout <name>` ends it, such as to use the web interface
in a browser.

Every operation is sent `--retries` more times, waiting `--timeout` for
responses each time, as switches often miss the first request while they
resolve the MAC address of the client. The GS308E with firmware 1.00.11
rejects unauthenticated reads of keys such as its VLANs (`vlanengine`,
`vlans802q`, `pvids`) and ports (`portspeeds`, `portmetrics`) with result code
`0x0F00`. Switches with hash encryption replace their nonce on every read, so
every authenticated attempt hashes the password with a fresh nonce. In
`vlans802q`, such as `1t1u2+3`, the ports after `t` are tagged and those after
`u` untagged members of the VLAN.

### Rollout

Once the secret bundle of a cluster is imported, the server
[rolls it out](#cluster-rollouts) whenever a push changes its directory, so
that its `secrets.yaml` does not have to exist on disk.

`up cluster import <cluster>` imports the `secrets.yaml` of a cluster, or the
file of `--file`, into the secret provider of the server, as `TALOS_SECRETS`
in the folder `/clusters/<cluster>` of `prd`. This is done once per cluster
and is not part of its lifecycle. The bundle must be complete and its
Kubernetes certificate authority must be the `certificateAuthority` of the
`meta.yaml`. A different bundle that was already imported is only replaced
with `--force`, as the nodes only accept configs of the bundle they were
installed with.

`up cluster rollout <cluster>` applies the configs of a cluster from the
cluster directory on disk, such as to try changes that are not pushed yet:
it fetches the imported bundle, generates the configs and applies them to
one node after another. The bundle, the configs and the
`talosconfig` only exist in memory and are never written to disk. After every
node, the rollout waits until
Talos reports it as running and ready again, which means that the services
the change restarted are healthy, and it stops at the first node that fails
or is not ready within 30 minutes, leaving the nodes after it alone. Talos
applies configs without rebooting, so changes that need a reboot take effect
with the next one, such as with `up talos apply --reboot`. Unlike the
`TalosRollout` [task](#architecture) of the server, it does not upgrade
Talos.

### Asset labels

The page of a machine prints its asset label on a NIIMBOT D11 label printer
via Web Bluetooth: a QR code that links to the page, the name of the machine,
the MAC address of its first interface and the contact lines of the settings,
which the user in the sidebar links to. The settings are stored in the
browser. Web Bluetooth requires Chrome or Edge, which on Linux also need
`chrome://flags/#enable-experimental-web-platform-features`.

The D11 also supports classic Bluetooth, over which BlueZ may connect it
instead of Bluetooth LE, so that it offers no services and printing fails.
Set `Experimental = true` in the `[General]` section of
`/etc/bluetooth/main.conf`, restart `bluetooth` and make BlueZ prefer
Bluetooth LE for the printer:

```bash
bluetoothctl bearer <address of the printer> le
```

The preferred bearer only exists once BlueZ saw the printer over both, so
if `bluetoothctl info` does not list `PreferredBearer`, scan for it first with
`bluetoothctl --timeout 10 scan le`. To debug the connection, set
`window.DEBUG = true` in the console of the browser, which then logs the
connection attempts and the packets exchanged with the printer.

### Client configuration

The server serves the configuration of its clients at the public path
`/.well-known/up-configuration` (`pkg/discovery`). It has the shape of a
Kubernetes resource, so that more settings can be added to its spec later:

```yaml
apiVersion: up.nicklasfrahm.dev/v1
kind: ClientConfiguration
metadata:
  name: default
spec:
  authentication:
    type: OIDC
    oidc:
      issuer: https://auth.nicklasfrahm.dev
      clientID: up
      scopes: [openid, profile, email, "federated:id"]
      redirectURL: http://localhost:18080/callback
status:
  version: v0.180.0
```

`spec.authentication.type` selects how clients authenticate:

- **`OIDC`** (default): Sign in with OpenID Connect as the public client
  `oidc.clientID` of `oidc.issuer`, requesting `oidc.scopes`. The server
  advertises its own `UP_OIDC_*` settings, so that it accepts the ID tokens.
  `oidc.redirectURL` (`UP_CLIENT_OIDC_REDIRECT_URL`) must be an `http` URL
  with a port on the loopback interface, so that a server cannot make its
  clients listen elsewhere, and must be registered with the issuer, as Dex only
  accepts listed redirects. Port `0` picks a free port for issuers that accept
  any loopback port.
- **`Exec`**: Run `exec.cmd` with `exec.args`, which prints the bearer token,
  configured with `UP_CLIENT_EXEC_CMD` and `UP_CLIENT_EXEC_ARGS`.

## Architecture

The API is specified by a single OpenAPI specification in
`pkg/api/openapi.yaml`, which is browsable at `/docs`. Its Try it panels
send requests with the session of a signed in user, or with a bearer token
entered in the sidebar. Every operation is
tagged with the domain that serves it. Each domain lives in
`pkg/domain/<domain>` and follows the same layout:

| File                | Purpose                                                                 |
| ------------------- | ----------------------------------------------------------------------- |
| `oapi-codegen.yaml` | Generates the operations tagged with the domain's name.                 |
| `api.gen.go`        | Models and `net/http` server generated by `oapi-codegen`.               |
| `router.go`         | Implements the generated strict server interface.                       |
| `service.go`        | Business logic.                                                         |
| `repository.go`     | Data access.                                                            |

The domains are:

- **configuration**: Serves the platform GitOps repository. Commits are
  fetched shallowly into memory and served with stale-while-revalidate
  semantics: a snapshot is revalidated with a cheap `ls-remote` once it is older
  than `UP_GIT_MAX_AGE`, while the stale snapshot keeps being served. The
  snapshot is pre-warmed on startup and `/readyz` reports ready once it loaded.
- **service**: Services defined in `deploy/services/<name>` and their instances
  in `deploy/clusters/<cluster>/<tenant>/<name>.yml`, with value files resolved
  in the same order as the ArgoCD `ApplicationSet`.
- **chart**: Helm charts in `charts/`. The latest stable version of every
  dependency is looked up upstream, in the `index.yaml` of classic Helm
  repositories or in the tags of OCI registries (`pkg/helmrepo`), to show
  available updates. Results are cached for an hour.
- **cluster**: Kubernetes clusters defined by `clusters/<name>/meta.yaml`, with
  their node pools and nodes. The lifecycle of each cluster's Kubernetes
  version comes from [endoflife.date](https://endoflife.date/kubernetes)
  (`pkg/endoflife`): supported, maintenance (critical fixes only) or end of
  life. The Talos version is compared with the releases of siderolabs/talos,
  read from the tags of its Git repository (`pkg/releases`). Each cluster is
  linked to the directory in `deploy/clusters` with the same location, such
  as `prd-cph02` for `cph02`, to show the releases deployed to it.
- **machine**: Physical machines defined in `deploy/machines/<name>.yaml`,
  with their hardware and network interfaces. Each machine is linked to the
  cluster nodes of the same name in `clusters/<name>/meta.yaml`; machines
  without a node are unassigned.
- **identity**: The identity that a request was authenticated as, served at
  `/api/v1/whoami` as an `Identity` resource whose `metadata.name` is the
  subject and whose `status` holds the name, email address, groups and expiry
  of the session, like a SelfSubjectReview of Kubernetes. It backs `up login`
  and `up whoami`.
- **task**: Changes to the repository that are proposed as pull requests,
  listed under **Tasks** in the web interface. Each task has an ID, which is
  a UUID v7 that sorts by creation time, a `type`, an `application` (the
  chart it changes), optional `targets`, and a phase:

  | Phase       | Meaning                                                        |
  | ----------- | -------------------------------------------------------------- |
  | `Open`      | Created, but not started yet.                                  |
  | `Running`   | Opening its pull request, or waiting for it to be merged.      |
  | `Completed` | Its pull request was merged.                                   |
  | `Failed`    | It could not be planned or open its pull request, or it was closed unmerged. |
  | `Canceled`  | The base branch already contains its change, so it was closed. |

  A task changes its application in a single pull request, and only one
  task of a type and application is in progress at a time. Each target is a
  `service` with an optional `key`, whose meaning depends on the type:

  - `ChartUpgrade` upgrades the dependencies of the chart named by
    `application` (its directory in `charts/`) to their latest upstream
    version in `Chart.yaml`: those whose names its targets give, or all of
    them without targets. Its targets have no key. It bumps the chart's
    version by the largest change of any upgraded dependency (major, minor or
    patch) and moves `appVersion` along if it was the version of an upgraded
    dependency. Only the values are replaced, so comments and formatting are
    kept.
  - `ChartRelease` releases the version in `charts/` of the chart named by
    `application` to the outdated instances of the services its targets name,
    or to all instances that deploy it without targets. The `key` of a target
    is the dotted path of the value in the release files that holds the
    version, `chart.tag` by default, such as `image.tag`. An optional
    `version` is released instead of the version in `charts/`, to all
    selected instances that deploy another version, so that a release can
    also roll back.
  - `TalosRollout` rolls out the cluster named by `application` (its
    directory in `clusters/`) from the served commit, one node after
    another, without a pull request, so that a single run can upgrade Talos,
    upgrade Kubernetes and change settings. It has neither targets nor a
    version. Its workflow plans the rollout in a step, which records the
    nodes in order, the pools of the control plane first, so that no kubelet
    is newer than the API server, and which of them run an older version of
    Talos than `talosVersion`, or that version from another Image Factory
    schematic than the installer image of their config, such as one without
    its extensions, with that installer image, which must be tagged with
    `talosVersion`. Every node is then rolled out in steps: a node that is
    behind is told to upgrade once all nodes of the cluster are ready, unless
    it already runs the version from the schematic, and awaited up to 30
    minutes until it runs both and is ready again. Then the config of the
    served commit is applied to it, which changes its settings, and it is
    awaited until it is ready again. A rollout that changes the version of
    Kubernetes (`kubernetesVersion`) upgrades it as `talosctl upgrade-k8s`
    does. Planning fails unless every node runs, once upgraded, a version
    of Talos that supports it, it is a patch or the next minor version of
    the oldest kubelet, and the cluster uses no flag, feature gate,
    admission plugin or API version that it removes. The configs keep the
    images of Kubernetes that the nodes run, and once they are applied, the
    new images are pulled on every node and every component is upgraded on
    every node that runs it, each before the next: `kube-apiserver`,
    `kube-controller-manager` and `kube-scheduler` on the control plane,
    then the kubelets, the control plane first. Every component is awaited
    until the Kubernetes API reports its mirror pod, or its node with the
    version of the kubelet, as ready. As with `talosctl upgrade-k8s`, nodes
    are not drained, as their pods keep running while a component restarts.
    Last, the bootstrap manifests that Talos renders, such as CoreDNS and
    the inline manifests of the config, are synced with server-side apply,
    with the defaults of `talosctl upgrade-k8s`: objects that belong to no
    other inventory are adopted, objects that the manifests no longer
    contain are pruned, objects whose immutable fields changed are not
    recreated, and the changed objects are awaited up to 5 minutes.
    A worker that cannot be reached is skipped, but Kubernetes is only
    upgraded with the whole control plane. An upgraded node drains itself,
    installs the image and reboots, so the rollout goes on if it drains the
    replica that runs the workflow, which another replica resumes. Nodes are never
    downgraded, and nodes that do not respond, such as new nodes in
    maintenance mode, are only applied. Rollouts of a cluster run one after
    another: a rollout that is created while another one runs is queued and
    starts once it ended, while a rollout is not created if one is already
    queued, which rolls out the commit that is served when it starts. Once
    planned, its status shows that commit (`status.commit`) in place of a
    pull request: the commit of the push that queued it or a newer one,
    whose first line of the message titles the task.
  - `KubernetesUpgrade` and `TalosUpgrade` bump the version of Kubernetes or
    Talos that the `meta.yaml` of the cluster named by `application` pins by
    one step, the `upgradeVersion` of the cluster's status, in a pull request.
    Merging it queues the `TalosRollout` of the cluster, which upgrades the
    nodes. Kubernetes is upgraded one minor version at a time, to the latest
    release of the next minor version, or of the current one, that the
    cluster's Talos version supports. Talos is upgraded to the latest patch of
    its minor version, or else of the next one, if it can upgrade to it and it
    supports the cluster's Kubernetes version. Both follow the compatibility
    matrix of the Talos library in `go.mod`, so releases newer than it are not
    upgraded to. A `TalosUpgrade` also tags the installer images of the
    cluster's config patches that are tagged with the old version, which
    must be published already unless the image factory
    (`factory.talos.dev`) builds them. Neither has targets nor a version.
  - `RegistryCleanup` applies the cleanup policies to the artifacts of the
    registry without a pull request. Its `application` is `registry` and its
    targets name the policies it applies, or all of them without targets.
    Its steps delete the versions of one artifact after another
    (`DeleteVersions`), record the runs of the policies (`RecordRuns`) and
    index the artifacts of the registry again (`RefreshArtifacts`). Cleanups
    run one after another: one is not created while another one is queued.
  - `TalosRelease` adopts a new Talos release: it upgrades the Talos
    overlays under `patches/` of the organization named by `application`,
    such as `nicklasfrahm-dev`, to the latest stable Talos release, minor
    releases included, in a pull request
    with auto-merge, so that it squash merges once CI built the patches,
    which then publishes their installer images. Its `talos.json` pins the
    release, the siderolabs/pkgs version that the release is built from
    (read from `pkg/machinery/gendata/data/pkgs` in siderolabs/talos at its
    tag) and the `vendorHash` of every installer module it lists. Every
    module requires the `talos/pkg/machinery` of the release, which up
    upgrades with the `go` command (`go get` and `go mod tidy`) before it
    vendors the module (`go mod vendor`) and hashes the vendored files as Nix
    does. The root module, which up is built from, requires that
    `talos/pkg/machinery` too (`go get` and `go mod tidy`, as Nix does not
    build it), unless it already requires the release or a newer one: its
    compatibility matrix is what tells up which `TalosUpgrade` a release
    supports, so the upgrades to a new minor release are offered once this
    pull request merged and up was deployed. Without the `go` command, the
    patches are not upgraded. Every
    replica checks for a newer stable release hourly and creates its task
    under an ID derived from the organization and the release, so that each
    release is upgraded to once, even if its task failed or its pull request
    was closed; retry a failed one to try again. While a pull request is
    open, newer releases rebase it instead. It has neither targets nor a
    version. It runs without anyone creating or merging it, and the
    installer images it publishes are what a `TalosUpgrade` of a cluster
    that uses them waits for. Auto-merge relies on the required checks of
    the base branch, which include building the patches.

  The web interface starts a `ChartUpgrade` of a chart and a `ChartRelease`
  to all of its instances from the page of the chart, and these and the
  upgrades of clusters from the to do list of the overview. The CLI takes the
  targets as a comma-separated list of `service[:key]`:

  ```bash
  up task create --type ChartUpgrade --application dex
  up task create --type ChartUpgrade --application dex --targets postgresql
  up task create --type ChartRelease --application cert-manager --targets cert-manager,envoy-gateway:image.tag
  up task create --type ChartRelease --application cert-manager --version 1.19.1
  up task create --type TalosRollout --application prd-cph02
  up task create --type KubernetesUpgrade --application prd-cph02
  up task create --type TalosUpgrade --application prd-cph02
  up task create --type RegistryCleanup --application registry --targets clean-up-outdated-artifacts
  up task create --type TalosRelease --application nicklasfrahm-dev
  up task status <id>
  ```

  Tasks other than `TalosRollout` and `RegistryCleanup` are backed by their pull requests, so all
  replicas see the same tasks and they survive restarts: up commits to the branch `up/tasks/<id>`, opens a
  pull request against `UP_GIT_BRANCH`, labels it `up-task` and records the
  task in a hidden marker in its description. Every task runs as a durable
  [workflow](#workflows) whose ID is the task's ID. Tasks are listed from
  the table `tasks` in the database, which all replicas share, so listing
  them makes no request to GitHub. Their workflows record their transitions
  in it, the events of their pull requests record changes, such as merges,
  right away, and every replica reconciles it with the labelled pull requests
  and the workflows of the last 24 hours once a minute, which catches changes
  that no event reported, such as without a webhook. A record is only
  replaced by a state that was updated at the same time or later, so the
  delayed list of GitHub does not undo a change. Creating a task (`POST /api/v1/tasks`) returns `201` with
  the `Open` task as soon as its workflow is queued; its progress, such as
  its pull request or why it failed, shows in its status subresource
  (`GET /api/v1/tasks/{id}/status`). Executed tasks, such as `TalosRollout`
  and `RegistryCleanup`, list their steps there (`status.steps`): `Plan`,
  which shows while the task plans, then the steps of its plan. A task whose
  change cannot be planned, such as for a chart that is up to date, fails
  with the reason. Tasks require the GitHub App, which needs read and
  write access to the **Contents** and **Pull requests** repository
  permissions and read access to **Issues**, to list the labelled pull
  requests. Without it, tasks are disabled. Read access to **Checks** shows
  whether the checks of the open pull requests of tasks run, passed or
  failed (`checks` of the pull request), read from the check runs of their
  head when the tasks are reconciled, so that the to do list of the overview
  shows a pull request that is merged automatically as waiting for CI or
  with failed checks. Without it, the state of the checks is unknown.
- **registry**: OCI artifacts in the GitHub Container Registry that belong
  to the configuration repository, such as the images of services and the
  published charts, read from the packages API of GitHub as the GitHub App.
  GitHub does not let apps list the packages of an organization, only read
  them by name, so the names are derived from the repository: `charts/<chart>`
  for every chart, `images/<service>` for every service in `cmd/` and every
  `ghcr.io/<owner>/...` reference in its files. Packages that GitHub links to
  another repository and packages the repository no longer mentions are not
  shown. Untagged versions, such as the
  images of the platforms of a multi-platform image, and referrer tags such
  as `sha256-<hash>` of attestations are left out, and the latest version is
  the highest stable semantic version among the tags, whose size is shown in
  the list. The page of an artifact lists all its tagged versions with when
  they were pushed and their compressed size, read anonymously from the
  manifests in the registry: the config and layers or, for a multi-platform
  image, those of all its platforms without attestations. Its total size
  counts the layers that versions share once, as the registry stores them
  once. The versions are read when the page is
  opened, while the layers of a version never change and are cached in
  memory. Tags that
  are not semantic versions, such as `latest` or `artifacthub.io`, are hidden
  until they are shown with a button. Without the GitHub App, the registry is
  unavailable.
- **cleanup policies**: Delete old versions of artifacts, configured on the
  registry page or via `/api/v1/cleanup-policies` and stored in the table
  `cleanup_policies` of the database. The web interface derives the ID of a
  new policy from its display name, such as `images-older-than-two-weeks`,
  with a suffix if it is taken. A policy matches artifacts whose whole
  name matches its RE2 pattern, such as `images/.*`; every artifact is
  cleaned up by the first policy it matches, by priority and then by name.
  A tagged version is deleted only if every condition that is set allows
  it: it is older than `olderThan` hours, calendar days or calendar months
  (`olderThanUnit`, days by default), it is not among the `keepLatest`
  newest versions and, unless `includeDeployed` is set, it is not deployed.
  At least one of `olderThan` and `keepLatest` must be set, and the
  newest version is always kept. Deployed versions are those the repository
  refers to: `ghcr.io/<owner>/<name>:<tag>` or `@<digest>` in any file,
  `repository` and `tag` in YAML, Helm dependencies, the chart of release
  files, the version and appVersion of `charts/<name>/Chart.yaml`, tags
  without a repository in `deploy/`, and the latest stable release. Nothing is
  deleted if the repository cannot be read. With a deleted version, its
  referrers, such as `sha256-<hash>.sig`, and its untagged platforms and
  attestations are deleted, unless a kept version references them; if the
  manifests of a kept version cannot be read anonymously, untagged versions
  are kept. Cleanups are `RegistryCleanup` [tasks](#architecture), which show
  their progress per artifact: the plan records what to delete, one step per
  artifact deletes its versions, then a step records the runs and a last step
  indexes the artifacts again, so that a cleanup interrupted by a restart
  resumes after the last artifact it cleaned up. They run one at a time. Every replica creates the cleanup of the
  current interval (`UP_CLEANUP_INTERVAL`, a day by default, counted from
  midnight UTC) every 5 minutes, under a task ID derived from the interval,
  so that only the first one creates it. Dry runs only list the versions they
  would delete. The last 5 runs of a policy are kept in the table
  `cleanup_runs` and shown, from the start of the cleanup and with a link to
  its task, in the Cleanup runs tab of the registry page, which also lists
  the cleanups that are queued or still plan, and at
  `/api/v1/cleanup-policies/{name}/runs`. A run of a policy can be scheduled
  there and on the page of the policy, which creates a cleanup of only that
  policy, unless another cleanup is queued. GitHub Apps cannot be granted the admin access to
  packages that deleting versions requires, so a cleanup starts the workflow
  [`delete-package-versions.yaml`](../../.github/workflows/delete-package-versions.yaml)
  of the configuration repository per artifact, on the served branch, which
  deletes the versions with the token of the workflow. It takes the package
  and a comma-separated list of version IDs and stops at the first version it
  cannot delete, so the untagged versions of a tagged version follow it. The
  cleanup awaits the run of every artifact, which it finds by its name, and
  then checks which versions are gone, reporting the others with a link to
  the run. This requires the GitHub App to have write access to the
  **Actions** permission and the configuration repository to have the
  **Admin** role in the **Manage Actions access** of every package.

### Command line

Every subcommand of up lives in a package of its own in `cmd/up/<command>`,
such as [`talos`](./talos) or [`serve`](./serve), which provides it with
`RootCommand() *cobra.Command`. [`main.go`](./main.go) only adds them to the
root command, which shows the banner and checks for a newer release. The
subcommands share:

| Package                                         | Purpose                                                                      |
| ----------------------------------------------- | ---------------------------------------------------------------------------- |
| [`internal/cli`](./internal/cli)                | Styles of the output, spinners, errors with hints and terminal detection.    |
| [`internal/client`](./internal/client)          | Client configuration, stored credentials and the session with a server.      |
| [`internal/clienttest`](./internal/clienttest)  | Fake issuer and server for the tests of the client commands.                 |

### Cache

The API and the web interface serve services, instances, charts, clusters,
machines and artifacts from a PostgreSQL database (`pkg/cache`) that all replicas
share, so that only one of them has to build them and a restarted replica
starts warm. Every kind has its own table, holding its resources as JSON, and
`cache_state` records the commit and time each table was last filled from.

- **Stale-while-revalidate:** Resources are fresh for 5 minutes. Older ones
  are still served while they are rebuilt in the background. Concurrent
  rebuilds within a replica are deduplicated with
  [singleflight](https://pkg.go.dev/golang.org/x/sync/singleflight).
- **New commits:** If the configuration a replica serves is newer than the
  commit a table was filled from, the table is rebuilt before it is served,
  so that new commits show up without waiting for the TTL.
- **Atomic replace:** A rebuild replaces all rows of a table in one
  transaction, so readers always see a complete set from a single commit.
  Rebuilds of a table are serialized with an advisory lock and never replace
  rows from a newer commit.
- **Pre-warming:** All tables are filled on startup once the configuration
  has been loaded.

The schema is migrated on startup with [goose](https://github.com/pressly/goose)
from the migrations in [`pkg/cache/migrations`](../../pkg/cache/migrations).
up does not start without the database.

### Workflows

Tasks run as durable workflows (`pkg/workflow`) with
[DBOS Transact](https://github.com/dbos-inc/dbos-transact-golang), which
records them in the same database, in the `dbos` schema that DBOS migrates
on startup. A task plans its change, checks for an equal task, commits the
change, creates its branch, opens its pull request and labels it, each in a
step whose result is recorded.

- **Resuming:** Every replica resumes the workflows that are in flight when
  it starts, after their last completed step, so that a restart neither
  loses a task nor leaves a branch without a pull request or a pull request
  without its label. Steps are retried and may run twice, such as when a
  replica resumes a workflow during a rolling restart, so they are
  idempotent: an existing branch or pull request of the task is reused.
- **Deduplication:** Tasks are queued with the deduplication ID
  `<type>/<target>`, so that replicas never run two equal tasks at once.
  Executed tasks, such as `TalosRollout`, are queued on the queue
  `executions` with the partition key `<type>/<application>` instead, which
  runs one workflow per partition key at a time, in the order they were
  queued (`StartOptions.PartitionKey`).
- **Tracing:** A workflow started while serving a traced request records the
  trace context with its input and continues the trace when it runs, also on
  another replica or after a restart: starting it, the workflow and every
  step that runs get spans, and the GitHub requests and events of the steps
  join the trace. Workflows started outside of a trace run without spans.
- **Changing workflows:** Workflows in flight resume with the code of the
  release that runs them, which replays the steps they recorded, so their
  steps must not change under them. Replicas only resume the workflows of
  their application version, which is the major version of up, with or
  without the prefix `v`, or `0` for builds without a semantic version, such
  as `dev` (`workflowAppVersion` in
  [`serve`](./serve/serve.go)). A major release therefore leaves the
  workflows in flight of the previous one behind. Within a major version:
  - Small changes are patches: `if patched, _ := ctx.Patched("name"); patched`
    takes the new path in workflows that had not passed this point before
    the release, while the others keep the old one. Once none takes the old
    path, replace the branch with `ctx.DeprecatePatch("name")`, and remove
    that once no workflow that recorded the patch runs anymore.
  - Larger changes are a new version of the workflow, added to its
    `workflow.Versions`, such as `{1: runV1, 2: run}`. Every version is
    registered as `<name>/v<version>`, such as `task/v2`, and runs side by
    side with the others: the workflows in flight finish with the version
    they started, while every new workflow starts the latest version. Keep
    a version as it is until none of its workflows is queued or running
    anymore, then remove it. Versions share their input and output types,
    so a new version may only add fields to them.

### Events

Replicas and API clients learn about changes from events (`pkg/eventbus`),
which are [CloudEvents](https://cloudevents.io) in the structured JSON format
whose `data` is the API resource they are about. The event types, channels
and payloads are described by the AsyncAPI document
[`pkg/eventbus/asyncapi.yaml`](../../pkg/eventbus/asyncapi.yaml).

| Type                                           | Published when                                                              |
| ---------------------------------------------- | --------------------------------------------------------------------------- |
| `dev.nicklasfrahm.up.revision.updated.v1`      | The served branch moved to a new commit.                                    |
| `dev.nicklasfrahm.up.task.created.v1`          | The pull request of a task was opened.                                      |
| `dev.nicklasfrahm.up.task.updated.v1`          | The pull request of a task was rebased, reopened or its auto-merge changed. |
| `dev.nicklasfrahm.up.task.completed.v1`        | The pull request of a task was merged.                                      |
| `dev.nicklasfrahm.up.task.failed.v1`           | A task failed or its pull request was closed.                               |
| `dev.nicklasfrahm.up.task.canceled.v1`         | The base branch superseded a task.                                          |
| `dev.nicklasfrahm.up.artifact.published.v1`    | A version of an image or chart was pushed or tagged.                        |
| `dev.nicklasfrahm.up.scan.completed.v1`        | The vulnerability scans of an artifact changed.                             |
| `dev.nicklasfrahm.up.cleanuppolicy.set.v1`     | A cleanup policy was created or updated.                                    |
| `dev.nicklasfrahm.up.cleanuppolicy.deleted.v1` | A cleanup policy was deleted.                                               |
| `dev.nicklasfrahm.up.cleanup.started.v1`       | A cleanup started to apply the cleanup policies.                            |
| `dev.nicklasfrahm.up.cleanup.completed.v1`     | The cleanup policies were applied.                                          |

- **Transport:** Events are stored in the table `events` of the cache's
  database and announced with `NOTIFY up_events` in the same transaction.
  Every replica listens on a dedicated connection and catches up from the
  table after it reconnected. Events are kept for 7 days.
- **Idempotency:** Events are identified by their `source` and `id`, which
  are derived from the fact they describe, such as `main@<commit>` or
  `<task>:completed`. The webhook and every replica that notices a fact
  publish it with the same event, which is only stored and delivered once.
- **Delivery:** Broadcast subscriptions run on every replica. Exclusive
  subscriptions run on one replica per event, which claims it in the table
  `event_claims`. Failed events are retried with a growing backoff, up to 5
  attempts, and events of a replica that stopped are taken over after 5
  minutes. Events published while no replica ran are handled on startup if
  they are younger than an hour.
- **Producers:** A replica publishes every commit it loads, and with
  `UP_GITHUB_WEBHOOK_SECRET`, the webhook of the GitHub App at
  `POST /api/v1/webhooks/github` publishes pushes to `UP_GIT_BRANCH`,
  closed or reopened pull requests of tasks, auto-merge being enabled or
  disabled on them, and published container packages linked to the
  repository right away. Tasks publish their transitions; without a webhook,
  merged and closed pull requests and changes of their auto-merge are noticed
  when the tasks are reconciled with their pull requests.
- **Consumers:** When a new commit is announced, every replica serves it
  right away and reloads the tasks, one replica fills the caches from it and
  one replica rebases the pull requests of all running tasks onto it: their
  change is planned again on top of the new commit and replaces the task's
  commit on its branch. Tasks whose change the new commit already contains
  are canceled: their pull request is labelled `up-task-canceled`, closed
  with a comment and its branch deleted. Branches that hold commits the task
  did not make, such as fixes pushed by hand, are not rebased. When a task
  changes, every replica records it and renders the pages showing it again. When a version of an artifact is published, one replica
  rebuilds the artifacts in the cache unless they were refreshed after the
  publication, which coalesces the packages of a release, and every replica
  renders the pages of the registry again once they were rebuilt. The same
  happens after a cleanup. When a cleanup policy changes or the policies were
  applied, every replica renders them again.

API clients stream all events as server-sent events from `GET /api/v1/events`,
authenticated like the rest of the API. Every server-sent event is named
after the CloudEvent type and identified by its sequence, so that clients
resume with `Last-Event-ID` or `?after=<sequence>`; `?type=<prefix>` filters
by type:

```bash
curl -N -H "Authorization: Bearer $TOKEN" 'https://up.nicklasfrahm.dev/api/v1/events?type=dev.nicklasfrahm.up.task.'
```

Webhooks are delivered to `https://up.nicklasfrahm.dev/api/v1/webhooks/github`
with the secret `UP_GITHUB_WEBHOOK_SECRET`, stored in Infisical (prd,
/platform/up), by two senders:

- The GitHub App, subscribed to the **Push** and **Pull request** events.
- A webhook of the repository, subscribed to the **Packages** event, as
  GitHub Apps cannot subscribe to package events.

Without a webhook, published artifacts show up when the cache expires after
5 minutes.

### ArgoCD webhooks

With `UP_ARGOCD_TOKEN_FILE`, up forwards every push to
`UP_GIT_BRANCH` to the ArgoCD instances of the clusters it affects, so that
they sync right away instead of with their next poll. A cluster has an
instance if it deploys the `argocd` chart, served at
`https://argocd.<cluster>.<domain>`, and a push affects it if it changed a
file in `deploy/clusters/<cluster>` or a value file of one of its releases.
One replica sends the push to `/api/webhook` (argocd-server) and
`/api/webhook/applicationset` (applicationset-controller). The gateway
admits only the projected token of up's service account for the audience
`argocd-webhook`, which it verifies with the keys of the issuer of prd-cph02
(`webhook.auth` of `charts/argocd`). ArgoCD has no webhook secret and
accepts the pushes with `ARGOCD_WEBHOOK_ALLOW_UNAUTHENTICATED`.

### Cluster rollouts

With `UP_TALOS_ROLLOUT`, one replica queues the `TalosRollout`
[task](#architecture) of every cluster whose directory in `clusters/` a push
to `UP_GIT_BRANCH` changes, or of every cluster if GitHub truncated the push,
once the pushed commit is served. Clusters without an [imported](#rollout)
secret bundle are skipped. The task generates the configs in memory from the
served commit and the bundle and rolls out the nodes through their Talos API
in a durable workflow, as a rollout outlasts the lease of an event and may
drain the replica that runs it. A rollout stops at the first node that fails
or is not ready in time, leaving the nodes after it alone, until the next
rollout of the cluster; nodes ignore configs that they already run. A push
whose task could not be created is retried like any other event. Rollouts
are disabled without webhooks or a secret provider.

### Secrets

up proxies the secrets of services to a pluggable secret provider, selected
with `UP_SECRET_MANAGER_PROVIDER`. Providers implement the `secret.Provider`
interface in `pkg/domain/secret` and are registered by name; the first one is
Infisical (`pkg/domain/secret/infisical`). The secrets of a service in an environment
are stored in the folder `/<tenant>/<service>` of that environment of the
provider, where the tenant is resolved from the release files of the service.
A service deployed to several tenants of an environment is rejected, as is an
environment the service is not deployed to.

```bash
up secret set DATABASE_URL --env prd --svc up            # Prompts for the value.
up secret set PRIVATE_KEY --env prd --svc up < key.pem   # Reads it from stdin.
up secret list --env prd --svc up
up secret get DATABASE_URL --env prd --svc up
up secret unset DATABASE_URL --env prd --svc up
```

The commands live in [`secret`](./secret). Keys are environment variable
names in upper case, such as `DATABASE_URL`.
Values are never taken from the command line, so that they stay out of the
history of the shell. The service page shows the secrets of every environment
in its **Secrets** tab with masked values, which are revealed one at a time
and masked again with the eye in their field. Values can be copied whether
they are revealed or not.
Every read of a value and every change is logged with the user, and changes
are published as `secret.set.v1` and `secret.deleted.v1` events, which never
carry the value.

up signs in to Infisical without a password: the JWT Auth of its machine
identity verifies a projected token of the ServiceAccount
`system:serviceaccount:platform:up` with the audience `infisical`, using the
public keys of the issuer of the cluster at
`https://oidc.prd-cph02.nicklasfrahm.dev/openid/v1/jwks` with the issuer
`https://oidc.prd-cph02.nicklasfrahm.dev`. Universal Auth with a client ID and
secret is supported, too.

The `service` chart syncs the folder with an `ExternalSecret` of the External
Secrets Operator (`charts/external-secrets`) into the Secret
`<service>-secrets`, which the container receives with `envFrom`. Pods pick up
changes when they restart.

### Vulnerabilities

Every platform of the tagged versions of the images in the registry is scanned
for known vulnerabilities, which the artifact page and the API
(`/api/v1/artifacts/{name}/scans`) show with a CycloneDX SBOM of every image.

- **Storage:** Scans are stored in tables prefixed with `vulnerability_` in the
  cache's database, migrated separately into `vulnerability_db_version`. The
  web interface and the API read summaries and pages of findings from there,
  so that replicas do not hold scans in memory.
- **Rescans:** The analysis of images and their layers is cached in the
  database, too, so that a newer vulnerability database rescans images without
  pulling them again. SBOMs only depend on an image and are written once.
- **Events:** A replica that saved scans publishes `scan.completed.v1`, on
  which every replica renders the artifact pages again.
- **Scanning:** With `UP_SCAN_ENABLED`, the replica that holds an advisory lock
  of the database scans in the background every `UP_SCAN_INTERVAL` and when
  the artifacts were refreshed. It embeds [Trivy](https://trivy.dev) as a
  library, keeps its vulnerability database in `UP_SCAN_DIR` and analyzes one
  layer at a time. Images are analyzed once and rescanned from their cached
  analysis whenever the database was updated, every few hours.
- **Builds:** Only builds with the `scanner` tag, such as the image, link
  Trivy, which doubles the size of the binary. The CLI of the releases leaves
  it out, which `TestCLIWithoutScanner` checks.

### API resources

All API resources follow the shape of Kubernetes resources:

```json
{
  "apiVersion": "up.nicklasfrahm.dev/v1",
  "kind": "Cluster",
  "metadata": { "name": "prd-cph02", "resourceVersion": "<commit>" },
  "spec": {},
  "status": {}
}
```

`spec` holds what the repository declares, `status` what is derived or
observed, such as resolved value files or upstream versions. Lists have the
kind `<Kind>List` and hold their resources in `items`. The `resourceVersion`
is the commit of the configuration the resource was read from. `ObjectMeta`
and `ListMeta` are defined once in `pkg/meta` and referenced by the OpenAPI
specification of every domain. Errors are RFC 9457 problem details.

The web interface in `pkg/ui` is built with [templ](https://templ.guide) and
[htmx](https://htmx.org) following the atoms and components paradigm:

- `atoms`: Single elements without domain knowledge, such as badges and links.
- `components`: Compositions of atoms that render domain objects.
- `layouts`: Page frames.
- `pages`: Page skeletons without data.

Every page connects to an event stream at `/app/events/...`. The stream sends
rendered fragments on connect and again whenever a new commit of the
configuration is loaded. htmx swaps them into the elements whose `sse-swap`
attribute matches the event name. Pages showing data that changes outside of
the repository, such as tasks and the chart pages linking them, are also
rendered on every heartbeat.

## Authentication

Users always sign in with OpenID Connect against
[Dex](https://auth.nicklasfrahm.dev), also during local development, which
delegates to GitHub and only lets
members of the `nicklasfrahm-dev` organization in. up is registered as the
public client `up` in [`deploy/services/dex`](../../deploy/services/dex), so
it needs no client secret and uses PKCE instead (`pkg/auth`). Dex redirects
back to the root of up, such as `https://up.nicklasfrahm.dev/`, where requests
carrying an authorization response complete the sign in; all other requests
to the root redirect to `/app/`.

- **Web interface:** Opening a page without a session redirects to Dex. After
  signing in, the verified ID token is stored in an HTTP-only cookie and
  verified again on every request, so the server keeps no sessions and they
  survive restarts. Event streams end when the session expires, after which
  the page signs in again.
- **API:** Requests authenticate with the same session cookie or with an ID
  token issued to the client `up` as a bearer token. Unauthenticated
  requests are rejected with `401 Unauthorized`.
- **Authorization:** With `UP_OIDC_ALLOWED_GROUPS`, the `groups` scope is
  requested and only members of one of the groups are let in, such as
  `nicklasfrahm-dev:platform`.

The probes, static assets, the [client configuration](#client-configuration),
the API reference at `/docs` and the landing page at `/`, where users also end
up after signing out, are public. Everything else requires a session or token;
authentication cannot be turned off. up
discovers the issuer on startup and fails to start if it cannot reach it.

## Configuration

| Variable                                      | Default                                            | Description                                               |
| --------------------------------------------- | -------------------------------------------------- | --------------------------------------------------------- |
| `UP_ADDR`                                     | `:8080`                                            | Address to listen on.                                     |
| `UP_LOG_LEVEL`                                | `warn`                                             | One of `debug`, `info`, `warn` or `error`.                |
| `UP_GIT_URL`                                  | `https://github.com/nicklasfrahm-dev/platform.git` | GitOps repository.                                        |
| `UP_GIT_BRANCH`                               | `main`                                             | Branch to serve.                                          |
| `UP_GIT_MAX_AGE`                              | `1m`                                               | Age after which the snapshot is revalidated.              |
| `UP_CLEANUP_INTERVAL`                         | `24h`                                              | How often the cleanup policies of the registry apply.     |
| `UP_GITHUB_APP_ID`                            |                                                    | GitHub App ID. Omit for anonymous access.                 |
| `UP_GITHUB_APP_INSTALLATION_ID`               |                                                    | Installation ID of the GitHub App.                        |
| `UP_GITHUB_APP_PRIVATE_KEY_FILE`              |                                                    | Path to the PEM-encoded private key of the app.           |
| `UP_GITHUB_APP_PRIVATE_KEY`                   |                                                    | PEM-encoded private key, instead of the file.             |
| `UP_GITHUB_API_URL`                           | `https://api.github.com`                           | GitHub API, for GitHub Enterprise Server.                 |
| `UP_GITHUB_WEBHOOK_SECRET`                    |                                                    | Secret of the GitHub App's webhooks. Omit to poll.        |
| `UP_ARGOCD_TOKEN_FILE`                        |                                                    | Token for the webhooks of ArgoCD. Omit to not notify it.  |
| `UP_TALOS_ROLLOUT`                            | `false`                                            | Roll out the clusters that pushes change.                 |
| `UP_ENDOFLIFE_URL`                            | `https://endoflife.date`                           | endoflife.date API for Kubernetes lifecycles.             |
| `UP_DATABASE_URL`                             |                                                    | PostgreSQL database of the cache. Required.               |
| `UP_OIDC_ISSUER_URL`                          | `https://auth.nicklasfrahm.dev`                    | OpenID Connect issuer.                                    |
| `UP_OIDC_CLIENT_ID`                           | `up`                                               | Client registered with the issuer.                        |
| `UP_OIDC_REDIRECT_URL`                        | `http://localhost:8080/`                           | URL Dex redirects to after signing in.                    |
| `UP_OIDC_ALLOWED_GROUPS`                      |                                                    | Comma-separated groups that may sign in, or anyone.       |
| `UP_CLIENT_AUTH_TYPE`                         | `OIDC`                                             | Authentication of the clients, `OIDC` or `Exec`.          |
| `UP_CLIENT_OIDC_REDIRECT_URL`                 | `http://localhost:18080/callback`                  | Loopback redirect of the clients, for `OIDC`.             |
| `UP_CLIENT_EXEC_CMD`                          |                                                    | Command that prints a token, for `Exec`.                  |
| `UP_CLIENT_EXEC_ARGS`                         |                                                    | Comma-separated arguments of the command.                 |
| `UP_SECRET_MANAGER_PROVIDER`                  |                                                    | Secret provider, `infisical`. Omit to disable.            |
| `UP_SECRET_MANAGER_INFISICAL_URL`             | `https://eu.infisical.com`                         | Infisical, such as `https://app.infisical.com` in the US. |
| `UP_SECRET_MANAGER_INFISICAL_PROJECT_ID`      |                                                    | ID of the Infisical project of the secrets.               |
| `UP_SECRET_MANAGER_INFISICAL_IDENTITY_ID`     |                                                    | Machine identity for JWT Auth with a token.               |
| `UP_SECRET_MANAGER_INFISICAL_TOKEN_FILE`      |                                                    | Projected service account token for JWT Auth.             |
| `UP_SECRET_MANAGER_INFISICAL_KUBE_CONTEXT`    |                                                    | Kube context to request the token with, locally.          |
| `UP_SECRET_MANAGER_INFISICAL_KUBECONFIG`      | `$KUBECONFIG` or `~/.kube/config`                  | Kubeconfig of `UP_SECRET_MANAGER_INFISICAL_KUBE_CONTEXT`. |
| `UP_SECRET_MANAGER_INFISICAL_SERVICE_ACCOUNT` | `platform/up`                                      | Service account to request the token of.                  |
| `UP_SECRET_MANAGER_INFISICAL_AUDIENCE`        | `infisical`                                        | Audience of the requested token.                          |
| `UP_SECRET_MANAGER_INFISICAL_CLIENT_ID`       |                                                    | Universal Auth client ID, without an identity ID.         |
| `UP_SECRET_MANAGER_INFISICAL_CLIENT_SECRET`   |                                                    | Universal Auth client secret.                             |
| `UP_SCAN_ENABLED`                             | `false`                                            | Scan images, in builds with the `scanner` tag.            |
| `UP_SCAN_DIR`                                 | `/var/lib/up/scan`                                 | Files of the scanner, such as its database.               |
| `UP_SCAN_INTERVAL`                            | `30m`                                              | Interval of the scans of the images.                      |
| `UP_SCAN_MAX_IMAGE_SIZE`                      | `2Gi`                                              | Compressed size of the largest image scanned.             |

Tracing is configured with the standard
[OpenTelemetry environment variables](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/).
It is enabled as soon as `OTEL_EXPORTER_OTLP_ENDPOINT` or
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set, unless `OTEL_SDK_DISABLED=true` or
`OTEL_TRACES_EXPORTER=none`, and exports over `grpc` or, as selected by
`OTEL_EXPORTER_OTLP_PROTOCOL`, `http/protobuf`. Every request but the probes is
traced and continues the W3C trace context of the gateway, and its log line
carries the `trace_id`. The trace continues into the queries of the database,
the calls to other services, such as the OpenID Connect issuer and the Git
remote, which receive the trace context in their headers, and the handlers of
the published events, which carry it in the `traceparent` attribute of the
Distributed Tracing extension of CloudEvents. Background work
outside of a request does not start traces. The
[`service`](../../charts/service) chart sets these variables in the cluster.

## Deployment

Merging to `main` releases the repository and publishes the image
`ghcr.io/nicklasfrahm-dev/images/up:<version>` for `linux/amd64` and
`linux/arm64` ([`release.yaml`](../../.github/workflows/release.yaml)). up runs
on `prd-cph02` in the `platform` tenant with the generic
[`service`](../../charts/service) chart, configured in
[`deploy/services/up`](../../deploy/services/up), and is served at
<https://up.nicklasfrahm.dev> through the public web gateway. Only members of
`nicklasfrahm-dev:platform` may sign in. To roll out a new release, bump
`image.tag` in [`10-env-prd.yml`](../../deploy/services/up/10-env-prd.yml).

The cache is the CloudNativePG cluster
[`up-postgres`](../../deploy/services/up-postgres) in the same tenant. up reads
its connection string from the `uri` of the `up-postgres-cluster-app` secret.

## Development

Run up with hot reload and a PostgreSQL database for the cache:

```bash
make dev
```

This starts the stack in [`compose.yaml`](../../compose.yaml): PostgreSQL and
up running in a Go container as your user, sharing your Go caches.
[air](https://github.com/air-verse/air) regenerates the code, rebuilds and
restarts up whenever Go code, templates, OpenAPI specs or static assets
change. Open the UI at <http://localhost:8080/app/>: air's proxy serves it and
reloads open pages after every restart, while up itself listens on `:8081`.
The configuration is in [`.air.toml`](.air.toml).

To run air on the host instead, start only the database of the stack and
point up at it:

```bash
docker compose --profile dev up -d postgres
```

```bash
UP_DATABASE_URL='postgres://up:up@localhost:5432/up?sslmode=disable' make watch/up
```

To build and run up once without watching, use `make run/up ARGS=serve` with
the same `UP_DATABASE_URL`.

The tests of the cache against PostgreSQL run if `UP_TEST_DATABASE_URL`
points at a database whose tables they may clear, such as the one of the
stack.

Locally, up signs you in against Dex like in production: Dex accepts
`http://localhost:8080/`, the address of air's proxy, as a redirect URL of
the client `up`.

To manage secrets locally, run up on the host, where it signs in to
Infisical with a token of the service account of up that it requests with a
context of your kubeconfig, such as one added with `up cluster kubeconfig`.
Its credential plugin does not run in the container of the stack. Your user
needs to be allowed to create tokens of the service account:

```bash
UP_DATABASE_URL='postgres://up:up@localhost:5432/up?sslmode=disable' \
  UP_SECRET_MANAGER_PROVIDER=infisical \
  UP_SECRET_MANAGER_INFISICAL_PROJECT_ID=<project ID> \
  UP_SECRET_MANAGER_INFISICAL_IDENTITY_ID=<identity ID> \
  UP_SECRET_MANAGER_INFISICAL_KUBE_CONTEXT=oidc@prd-cph02 \
  make watch/up
```

Code generators and air run via `go generate ./...` and `go tool` and are
pinned as `tool` dependencies in `go.mod`.
