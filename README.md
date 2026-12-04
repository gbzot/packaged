# packaged

[![Latest Release](https://img.shields.io/github/v/release/gbzot/packaged)](https://github.com/gbzot/packaged/releases/latest)
[![Go Version](https://img.shields.io/github/go-mod/go-version/gbzot/packaged)](go.mod)
[![License: GPLv3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)

**Like `etcd`, but for packages.**

`packaged` is a Go-based CLI and system daemon that enforces consistent package versions across all containers in your Kubernetes deployments. Driven by a single declarative configuration file (`/etc/packaged/config.json`) and a persistent `systemd` timer, it continuously audits running containers and reconciles drift automatically.

---

## Motivation

In production Kubernetes clusters, container images are meant to be immutable—yet package drift still happens:

* **Long-lived or legacy workloads** where hotfixes or ad-hoc debugging tools are installed into running containers.
* **Heterogeneous base images** across deployments where a specific library or runtime version (e.g., `python311-base`, `openssl`, `curl`) must be strictly pinned for compliance or compatibility.
* **Emergency CVE patching** where rebuilding and rolling out dozens of container images across CI/CD pipelines takes longer than the allowed remediation window.

`packaged` bridges this gap by treating package versions as a declared state. It inspects every container in your target deployments, detects missing or mismatched versions, and installs or downgrades packages automatically—without requiring SSH access to nodes or manual `kubectl exec` loops.

---

## Architecture

`packaged` is designed to run on a dedicated Linux host (such as a bastion, management server, or control-plane node) as a system-wide `systemd` service.

### Core Components

| Component | Technology | Responsibility |
| :--- | :--- | :--- |
| **CLI Framework** | `spf13/cobra` | Subcommands (`init`, `sync`, `reset`), flags (`--config`, `--version`), and error handling. |
| **Configuration** | `spf13/viper` | Reads `/etc/packaged/config.json` with `PACKAGED_CONFIG_` environment variable support. |
| **Cluster Orchestration** | `k8s.io/client-go` | Connects to the Kubernetes API, enumerates pods/containers per deployment, and executes remote commands via SPDY/exec. |
| **Concurrency Engine** | Goroutines + Semaphore (`5`) | Audits up to 5 containers concurrently to maximize throughput without throttling the Kubernetes API server. Thread-safe logging is guarded by `sync.Mutex`. |
| **Package Manager Abstraction** | `dpkg` / `apk` / `rpm` | Auto-detects the container's package manager at runtime and uses sentinel errors (`errNotInstalled`, `errVersionMismatch`) to trigger targeted installs or downgrades. |
| **Scheduling & Persistence** | `systemd` (PID 1) | Runs `packaged.service` (`Type=oneshot`) every 15 minutes via `packaged.timer` (`Persistent=true`), surviving user logouts and server reboots. |
| **Packaging & Distribution** | GoReleaser + nFPM | Cross-compiles static binaries (`CGO_ENABLED=0`) for `linux/amd64` and `linux/arm64` and packages them as `.rpm` and `.deb` releases. |

### Reconciliation Flow

1. `packaged.timer` triggers `packaged.service` every 15 minutes (and 5 minutes after boot).
2. `packaged sync --config /etc/packaged/config.json` loads the kubeconfig and target deployments.
3. For each deployment in the configured namespace, `packaged` lists running pods and dispatches container checks into a bounded worker pool (max 5 concurrent workers).
4. Inside each container, `packaged`:
   * Detects the installed package manager (`dpkg`, `apk`, or `rpm`).
   * Queries the installed version of every package defined in `config.json`.
   * Evaluates the result against sentinel errors (`errNotInstalled` or `errVersionMismatch`).
   * Executes the appropriate install or downgrade command if drift is detected.
5. All stdout and stderr output is appended to `/var/log/packaged.log`.

### Raft Consensus (Roadmap)

`packaged` is architected with an eventual Raft Consensus Algorithm (RCA) layer in mind—allowing multiple `packaged` nodes to elect a leader, replicate desired package states, and provide high-availability reconciliation without duplicate execs against the same cluster. Currently, `packaged` operates in single-node mode driven by `/etc/packaged/config.json`.

---

## Installation

### Fedora / RHEL / Rocky / AlmaLinux (RPM)

Download and install the latest `.rpm` directly from GitHub Releases (replace `v0.1.1` and `amd64` with your target version and architecture):

```bash
sudo dnf install [https://github.com/gbzot/packaged/releases/download/v0.1.1/packaged_0.1.1_linux_amd64.rpm](https://github.com/gbzot/packaged/releases/download/v0.1.1/packaged_0.1.1_linux_amd64.rpm)
```

### Debian / Ubuntu (DEB)

```bash
curl -LO [https://github.com/gbzot/packaged/releases/download/v0.1.1/packaged_0.1.1_linux_amd64.deb](https://github.com/gbzot/packaged/releases/download/v0.1.1/packaged_0.1.1_linux_amd64.deb)
sudo apt install ./packaged_0.1.1_linux_amd64.deb
```

### From Source

Requires Go 1.21+ and `systemd`:

```bash
git clone [https://github.com/gbzot/packaged.git](https://github.com/gbzot/packaged.git)
cd packaged
go build -ldflags="-X 'gbzot/packaged/cmd.Version=dev'" -o packaged .
sudo ./packaged init
```

> **Note:** When installing via `.rpm` or `.deb`, the package manager automatically installs `/usr/bin/packaged`, `/etc/packaged/config.json`, and the `systemd` units in `/usr/lib/systemd/system/`. You do **not** need to run `packaged init` after a package install.

---

## Post-Install Setup

1. **Copy your kubeconfig to `/etc/packaged/`** (recommended for SELinux compatibility and root-owned permissions):

   ```bash
   sudo cp /path/to/your/kubeconfig.yaml /etc/packaged/kubeconfig.yaml
   sudo chmod 600 /etc/packaged/kubeconfig.yaml
   ```

2. **Edit `/etc/packaged/config.json`** with your cluster details, target deployments, and desired package versions:

   ```bash
   sudo vi /etc/packaged/config.json
   ```

3. **Enable and start the `systemd` timer:**

   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now packaged.timer
   ```

4. **Trigger an immediate test run and inspect the logs:**

   ```bash
   sudo systemctl start packaged.service
   cat /var/log/packaged.log
   ```

---

## Configuration

The default configuration file is located at `/etc/packaged/config.json`.

```json
{
    "Kubernetes": {
        "Kubeconfig": "/etc/packaged/kubeconfig.yaml",
        "Cluster": "cluster-name",
        "Namespace": "packaged-test",
        "Deployments": [
            "tiny-app-web",
            "api-worker"
        ]
    },
    "Packages": {
        "python311-base": "3.11.18",
        "curl": "8.5.0"
    }
}
```

### Configuration Reference

| Key | Type | Required | Description |
| :--- | :--- | :--- | :--- |
| `Kubernetes.Kubeconfig` | `string` | Yes | **Absolute path** to the kubeconfig file. Do not rely on `$KUBECONFIG` when running under `systemd`. |
| `Kubernetes.Cluster` | `string` | No | Target Kubernetes context/cluster name. Uses the kubeconfig's current context if omitted. |
| `Kubernetes.Namespace` | `string` | Yes | Kubernetes namespace containing the target deployments (defaults to `"default"`). |
| `Kubernetes.Deployments` | `[]string` | Yes | List of deployment names to audit and reconcile. |
| `Packages` | `map[string]string` | Yes | Key-value map of `<package-name>: "<exact-version>"`. |

---

## Usage

### CLI Commands

| Command | Description |
| :--- | :--- |
| `packaged sync` | Runs a one-off audit and reconciliation pass against all configured deployments. |
| `packaged sync --config <path>` | Runs `sync` using a custom configuration file path instead of `/etc/packaged/config.json`. |
| `packaged init` | *(Source installs only, requires `sudo`)* Copies the binary to `/usr/bin/packaged`, creates `/etc/packaged/config.json`, and writes `systemd` units to `/etc/systemd/system/`. |
| `packaged reset` | *(Requires `sudo`)* Stops and disables `packaged.timer`/`packaged.service`, deletes unit files, `/var/log/packaged.log`, and `/etc/packaged/`. |
| `packaged --version` / `-v` | Prints the installed binary version. |

### Managing the Service

```bash
# Check next scheduled run
systemctl list-timers packaged.timer

# Check status of the last sync run
systemctl status packaged.service

# Trigger a manual sync immediately
sudo systemctl start packaged.service

# Tail live sync logs
tail -f /var/log/packaged.log
```

---

## Known Issues, Limitations & Edge Cases

Because `packaged` mutates live containers from an external `systemd` host, be aware of the following operational constraints:

### 1. Ephemeral Container Filesystems
Changes made by `packaged` apply to the **writable layer of running containers**. If a Pod is restarted, evicted, scaled up, or rescheduled, the new container starts from the original container image and will drift until the next 15-minute `packaged.timer` cycle reconciles it. For permanent fixes, always update your base Dockerfiles/images.

### 2. SELinux on Fedora / RHEL
On SELinux-enforcing systems, `systemd` blocks executing binaries located in `/home` (`user_home_t` context) with `status=203/EXEC Permission denied`, and may block reading kubeconfigs stored in user home directories.
* **Fix:** Always install the binary to `/usr/bin/packaged` (handled automatically by the RPM and `packaged init` via file copy rather than `mv`, ensuring the `bin_t` label) and store your kubeconfig in `/etc/packaged/kubeconfig.yaml`.

### 3. Systemd PID 1 Environment Isolation
`systemd` services do not load user shell profiles (`~/.bashrc`, `~/.zshrc`). Setting `"Kubeconfig": "$KUBECONFIG"` in `config.json` will fail with `kubernetes.kubeconfig is empty or environment variable is not set`.
* **Fix:** Always use an absolute path in `/etc/packaged/config.json`.

### 4. Non-Root and Read-Only Containers
Package managers (`dpkg`, `apk`, `rpm`) require write access to system directories (`/usr`, `/var/lib/dpkg`, `/var/lib/rpm`, etc.) and typically require `UID 0` (root).
* Containers running with `securityContext.runAsNonRoot: true` or `securityContext.readOnlyRootFilesystem: true` **cannot** be mutated by `packaged` and will log permission errors.

### 5. Distroless and Minimal Images
`packaged` relies on executing shell and package-manager commands inside the container. Distroless, `scratch`, or stripped-down images that lack a shell or `dpkg`/`apk`/`rpm` binaries are not supported.

### 6. Package Downgrades & Upstream Repository Pruning
Upstream OS mirrors (especially Alpine `apk` and Debian `apt`) frequently prune older package versions when newer security releases are published. If `config.json` pins an older version that is no longer available in the container's configured repositories, install/downgrade operations will fail.

### 7. Air-Gapped / Restricted Egress Clusters
Target containers must have network access to their configured package repositories (or an internal mirror/proxy) to download missing or downgraded packages.

### 8. Log Rotation
`packaged.service` appends directly to `/var/log/packaged.log`. On high-churn clusters, this file will grow over time. Add a `/etc/logrotate.d/packaged` rule to rotate it automatically:

```text
/var/log/packaged.log {
    weekly
    rotate 4
    compress
    missingok
    notifempty
    copytruncate
}
```

### 9. Manual `init` vs. RPM/DEB Upgrades
If you previously ran `sudo ./packaged init` from source, it wrote unit files to `/etc/systemd/system/`. Installing the `.rpm` or `.deb` later places package-managed units in `/usr/lib/systemd/system/`, which `/etc/systemd/system/` overrides.
* **Fix:** Run `sudo packaged reset` before switching from a source install to an RPM/DEB package.

---

## License

GPLv3
