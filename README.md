<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/branding/icon.svg">
    <source media="(prefers-color-scheme: light)" srcset="assets/branding/icon-light.svg">
    <img alt="Homelab Builder icon" src="assets/branding/icon-light.svg" width="160">
  </picture>
</p>

# homelab-builder

`homelab` is a CLI for provisioning reproducible Kubernetes homelabs.

Today it creates a [k3s](https://k3s.io) cluster of one or more local
[Multipass](https://multipass.run) VMs and gives you a ready-to-use kubeconfig.
AWS and GCP providers are coming soon.

## Requirements

- macOS or Linux (amd64 or arm64)
- [Multipass](https://multipass.run/install) installed and running
- `kubectl` (optional, to talk to the cluster)

## Upgrading from v0.2.0

v0.3.0 changes how homelab VMs are named and how state is stored. It does not
recognize homelabs created by v0.2.0. Before upgrading, destroy each existing
homelab **with your v0.2.0 binary**:

```sh
homelab list
homelab destroy --name <name>
```

Then install v0.3.0 and recreate your homelabs.

## Install

Download the archive for your platform from the
[Releases](https://github.com/martinhWW/homelab-builder/releases) page, then:

```sh
tar -xzf homelab-builder_<version>_<os>_<arch>.tar.gz
sudo mv homelab /usr/local/bin/
homelab version
```

Each release includes a checksums file. To verify your download:

```sh
shasum -a 256 -c homelab-builder_<version>_checksums.txt --ignore-missing
```

On macOS, the binary isn't signed, so Gatekeeper may block it. Remove the
quarantine flag:

```sh
xattr -d com.apple.quarantine /usr/local/bin/homelab
```

### Build from source

Requires Go (see `go.mod` for the version).

```sh
git clone https://github.com/martinhWW/homelab-builder.git
cd homelab-builder
go build -o homelab .
```

Source builds report their version as `dev`.

## Usage

### Create a homelab

```sh
homelab create --name dev --nodes 3
```

This launches one Ubuntu 24.04 VM per node (2 CPUs, 4 GB memory, 15 GB disk
each), installs k3s, joins the workers to the cluster, waits until every node
is Ready, and writes a kubeconfig to your machine. Connect with:

```sh
export KUBECONFIG="$HOME/.homelab/dev/kubeconfig"
kubectl get nodes
```

Flags:

- `--name`: the homelab name (default `homelab`)
- `--nodes`: the total number of nodes, including the control plane (default
  `1`, maximum `15`)

#### Nodes and VM names

A homelab has one control-plane node (the k3s server, with Traefik disabled)
and `--nodes - 1` worker nodes (k3s agents). VMs are named after the homelab:

| `--nodes` | VMs |
|-----------|-----|
| 1 | `dev-cp-1` |
| 3 | `dev-cp-1`, `dev-worker-1`, `dev-worker-2` |

The control plane stays schedulable, so workloads can run on every node.
There is a single control plane, so the cluster is not highly available.

#### If create fails

`create` saves each VM to the homelab's state as soon as it launches. If it
fails partway, for example while joining a worker, either:

- rerun the same `homelab create` command to resume: VMs and k3s installs that
  already finished are skipped, or
- run `homelab destroy --name <name>` to remove everything that was created.

### Check status

```sh
homelab status --name dev
```

Shows each VM in the homelab with its role, state, IP address, and whether its
k3s node is Ready. A VM that was deleted outside of `homelab` shows as
`missing`.

### List homelabs

```sh
homelab list
```

Lists every homelab that `homelab` created, with its provider, how many of
its VMs are running, and its node count:

```
NAME     PROVIDER  STATE          NODES
dev      local     3/3 Running    3
staging  local     0/1 Running    1
```

Other Multipass VMs are never listed. `list` is read-only.

### Destroy a homelab

```sh
homelab destroy --name dev
```

Deletes every VM recorded in the homelab's state and removes its local files,
including the kubeconfig. VMs that are already gone are skipped, so this also
cleans up a homelab left half-built by a failed `create`. Asks for
confirmation unless you pass `--force`.

## How it works

Each homelab has a directory at `~/.homelab/<name>/` containing:

- `state.json`: records every VM that `homelab` created for this homelab
- `kubeconfig`: credentials for the cluster (treat as sensitive)

Ownership always comes from `state.json`, never from VM names. `create`
refuses to reuse a VM that isn't recorded in the homelab's state, and
`destroy` deletes only the VMs recorded there, so `homelab` never modifies VMs
it didn't create. `list` finds homelabs by their state files for the same
reason.
