# poolctl

`poolctl` is an experimental CLI for turning cheap/free VPS machines into a small personal compute pool for backend services.

The project is designed around a practical v1:

```txt
DNS -> Oracle Traefik ingress -> Nomad apps on Oracle/workers over WireGuard
```

The first target is personal projects, not enterprise high availability.

## Project Links

- Production dashboard: <https://control.sankalpjha.dev/>
- Repository: <https://github.com/blackdragoon26/Myprod>
- Agent provisioning runbook: [docs/agent-runbook.md](docs/agent-runbook.md)
- LLM operator guide: [docs/llm-operator-guide.md](docs/llm-operator-guide.md)
- Creator: [Sankalp Jha](https://sankalpjha.dev/)

## Goals

- Bring any manually-created VPS into the pool after SSH access exists.
- Prefer a stable Oracle OCI free-tier node as the control plane.
- Use temporary credit-based servers as workers that can be drained later.
- Keep infra overhead low enough that most compute remains available for apps.

## System Architecture
<img width="1144" height="1216" alt="poolctl" src="https://github.com/user-attachments/assets/a50486a0-5a0f-4593-b16b-38803c1cbb15" />


## V1 Stack

- Go CLI: `poolctl`
- Scheduler: Nomad
- Ingress: Traefik on Oracle
- Private networking: WireGuard
- DNS: Netlify DNS, with optional idempotent A-record creation and verification through the Oracle agent
- Secrets: managed Nomad Variables or an operator-installed legacy env file

Consul, provider API provisioning, per-node ingress, automatic database failover, and backup automation are intentionally out of v1.

## Current Commands

Local commands:

```sh
go run ./cmd/poolctl init
go run ./cmd/poolctl render
go run ./cmd/poolctl bootstrap-control-plane --dry-run
go run ./cmd/poolctl bootstrap-control-plane --apply
go run ./cmd/poolctl doctor
go run ./cmd/poolctl control-plane status
go run ./cmd/poolctl node list
go run ./cmd/poolctl node freeze oracle-main
go run ./cmd/poolctl app status sample-api
go run ./cmd/poolctl app render sample-api
go run ./cmd/poolctl app deploy sample-api
go run ./cmd/poolctl guard check
go run ./cmd/poolctl web
```

The default `sample-api` uses `traefik/whoami` so the first deployment can prove the control plane works before you bring a real backend image. After deploying it, smoke-test centralized ingress with:

```sh
curl https://api.sankalpjha.dev/
```

If that curl times out while `poolctl control-plane status` shows Nomad/Traefik active and the job is healthy, verify `api.sankalpjha.dev` still points to `ORACLE_PUBLIC_IP`, then inspect the Oracle VCN security list or NSG attached to the instance. If the error is immediate `Connection refused` while Traefik is listening on `*:80` or `*:443`, inspect Oracle's host `iptables` INPUT chain; some images reject public traffic before UFW's allow rules run. The generated bootstrap now inserts persistent `poolctl-ingress-http` and `poolctl-ingress-https` rules ahead of that reject.

`guard check` measures the machine it runs on, so run it on a node. The bootstrap installs a timer for it on Oracle; read its results with `journalctl -u poolctl-guard`.

To include the guard binary in the Oracle bootstrap bundle:

```sh
go build -o work/poolctl ./cmd/poolctl
go run ./cmd/poolctl bootstrap-control-plane --dry-run
```

## Web Dashboard

`poolctl web` starts a small operator dashboard powered by the same CLI command surface:

```sh
go build -o work/poolctl ./cmd/poolctl
./work/poolctl web --addr 127.0.0.1:8088
```

The dashboard reads `.poolctl/config.yaml` and `.poolctl/state.yaml`, runs HTTP/HTTPS smoke checks for configured apps, and exposes buttons for:

- control-plane status
- app render/deploy
- node freeze/unfreeze/drain
- DigitalOcean/manual VPS node registration
- guard check
- bundle render

For local use, auth is disabled when bound to loopback. The dashboard speaks plain HTTP, so do not bind it to a public interface. To reach it from another machine, keep it on loopback and use an SSH tunnel:

```sh
ssh -L 8088:127.0.0.1:8088 USER@MACHINE_RUNNING_POOLCTL_WEB
```

If it has to listen on another address, put a TLS proxy in front and set a long random password:

```sh
export POOLCTL_WEB_PASSWORD="$(openssl rand -base64 32)"
echo "$POOLCTL_WEB_PASSWORD"
./work/poolctl web --addr PRIVATE_IP:8088
```

Five wrong passwords from one address block its logins for 15 minutes. Behind a proxy all clients share that limit. Sessions end after 12 hours.

The production control dashboard is:

```txt
https://control.sankalpjha.dev/
```

`https://myprod-control.vercel.app/` redirects to the production dashboard.
The hosted dashboard shows the Oracle pool shape, runs
live HTTP/HTTPS smoke checks through `/api/smoke`, and calls the Oracle-local
`poolctl agent` through `https://api.sankalpjha.dev/__poolctl`. Human operators
normally authenticate with an invite-only Clerk email OTP. **Recovery token**
is the break-glass path for Clerk outages or rollout recovery, not the normal
sign-in method. Private SSH keys never enter Vercel or the dashboard.

The hosted dashboard can register a public container image as a managed app. Registration validates and persists the app name, image, domain, target node, container port, health path, CPU reservation, memory reservation, and DNS ownership mode in Oracle's agent store. When managed DNS is selected, the Oracle agent idempotently creates or verifies the Netlify A record and records propagation state. It never overwrites conflicting A, AAAA, or CNAME records. Registration does not deploy implicitly; **Deploy** remains a separately confirmed action and is blocked until managed DNS is ready.

**Resource Utilization** reads actual CPU, memory, and root-disk usage from Nomad's client stats endpoint for every registered node. These live host measurements are separate from the CPU and memory reservations shown for each managed app.

Hosted node controls operate on the real Nomad scheduler:

- **Freeze** disables scheduling eligibility while leaving existing allocations running.
- **Unfreeze** restores scheduling eligibility only when the node is not reserved or draining.
- **Drain** starts a detached Nomad drain; **Cancel drain** stops it and leaves the node frozen.
- **Reserve** assigns an empty worker exclusively to a project and makes it ineligible.
- **Release** clears project ownership but deliberately leaves the worker frozen until a separate Unfreeze confirmation.
- **Deploy** submits the rendered job and verifies that Nomad can read its resulting status.

The hosted app form accepts images and bounded non-secret environment
variables, and an optional fixed app-specific runtime environment mount.
Enabled agents provide dedicated screens for managed runtime secrets and
private GHCR connections, backed by encrypted Nomad Variables. Existing
`/etc/poolctl/apps/<app-name>.env` mounts remain supported unchanged. Persistent
volumes remain unsupported. Do not place credentials in ordinary app fields.

Each managed app also has a **CI tokens** control. The Oracle agent mints a
high-entropy deploy credential, shows it once, and stores only its digest.
Operators can rotate or revoke these app-scoped tokens live without restarting
the agent. This credential surface is intentionally separate from application
runtime secrets, which use the separate managed-credentials workflow or the
legacy operator-installed target-node file.

Reserved projects appear under **Project Reservations** beside the managed app inventory. They are shown separately because a reserved machine is infrastructure capacity, not evidence that an application has been deployed.

Powerful controls require an action-specific confirmation in both hosted and local dashboards. A confirmation reduces operator mistakes; the Oracle agent token and Nomad ACLs remain the actual authorization boundary.

Deployment notes live in [docs/deployment.md](docs/deployment.md). Production should be Git-driven from `main` through Vercel Git Integration.

Operator concepts and application handoffs are documented in
[docs/operator-faq.md](docs/operator-faq.md) and
[docs/application-onboarding.md](docs/application-onboarding.md).
The mandatory ARM64 artifact and repository CI/CD contract is documented in
[docs/arm64-application-cicd.md](docs/arm64-application-cicd.md).
Authentication and safe agent activation are documented in
[docs/operator-authentication.md](docs/operator-authentication.md). Agents and
other LLMs must begin with [docs/llm-operator-guide.md](docs/llm-operator-guide.md)
before changing production state.
Netlify credential setup and DNS lifecycle behavior are documented in
[docs/netlify-dns.md](docs/netlify-dns.md).

Before any agent adds another worker, follow
[docs/agent-runbook.md](docs/agent-runbook.md). The provider-specific selection
notes are in [docs/digitalocean-worker.md](docs/digitalocean-worker.md). The
local web dashboard can register an SSH-ready VPS and run the worker join flow
for Nomad/WireGuard; the hosted dashboard controls nodes after they are joined
and synchronized to the Oracle agent store.

## Roadmap

1. Local config/state and CLI behavior.
2. Nomad job generation.
3. Traefik provider configuration.
4. SSH bootstrap for Oracle control plane.
5. Deploy first app through Nomad and Traefik.
6. SSH bootstrap for worker nodes.
7. Expand managed DNS beyond the current Netlify A-record lifecycle.
8. SOPS/age secret injection.
9. Guard systemd timer.
10. WireGuard key/IP lifecycle for joined workers.

## Current Oracle Target

`poolctl init` writes a sample config for the Oracle control-plane VM. Set `public_ip` and `ssh_key` in `.poolctl/config.yaml` first; both are left empty because this repository is public. The VM looks like this:

```txt
user: ubuntu
public IP: set in .poolctl/config.yaml
overlay IP: 10.44.0.1
ssh key: set in .poolctl/config.yaml
OS: Ubuntu 22.04.5 LTS aarch64
disk: ~193 GB
memory: ~24 GB
```

Run this locally first:

```sh
go run ./cmd/poolctl bootstrap-control-plane --dry-run
```

That command only writes reviewable files under `work/rendered/`; it does not SSH into the server yet.

After review, this command copies the bundle to Oracle and runs the bootstrap script:

```sh
go run ./cmd/poolctl bootstrap-control-plane --apply
```

The generated bootstrap currently installs:

- Docker through Docker's convenience installer
- Nomad `2.0.4` from HashiCorp release archives with checksum verification
- Traefik `3.7.7` from GitHub release archives with checksum verification
- WireGuard `wg0` at `10.44.0.1/24`
- Nomad TLS and initial ACL bootstrap token
- Traefik Let's Encrypt HTTP-challenge certificates stored at `/var/lib/traefik/acme.json`
- host firewall rules for SSH, HTTP, HTTPS, and WireGuard ingress
- systemd units for Nomad, Traefik, and the optional `poolctl` guard timer

Running `work/rendered/bootstrap-control-plane.sh` on Oracle will mutate the server.

## Safety Defaults

- Nomad should bind to WireGuard/private addresses, not public interfaces.
- Only SSH, HTTP, HTTPS, and WireGuard should be public.
- A frozen node is made ineligible in Nomad; existing allocations continue running.
- Draining a node invokes Nomad drain and can migrate or stop allocations.
- Project reservations are worker-only, require no active allocations, and preserve exclusive ownership in the Oracle agent state.

### Managed secrets and private images

Enabled agents offer **Secrets & registry** per app and **Registry connections**
for private GHCR pulls. Save encrypted drafts, then explicitly apply and verify
only the selected app. Existing apps and older agents retain their current
behavior. See [the managed credentials guide](docs/managed-credentials.md).

## Agent compute workspaces

Operators can enroll bounded ARM64 and compute-only AMD64 worker capacity for private, detached compute. A workspace keeps its files between runs and releases its storage after explicit cleanup. See [workspace operations and enrollment](docs/compute-workspaces.md).
