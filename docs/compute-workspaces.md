# Agent compute workspaces

A workspace leases a private worker-local filesystem until the operator or its scoped agent releases it. Each command runs as a separate native Nomad batch job. Closing the client leaves the job running. After exit, Nomad frees its CPU and memory. A later command uses the same files. Pause stops the current command. Resume means submitting a new command against the retained files. Program checkpoints belong in that directory.

## Operator and agent workflow

Sign in to the hosted dashboard and open **Compute workspaces**. Reserve a named workspace and copy its ID and credential from the one-time dialog. Give the agent only those two values. **Inspect** shows the assigned worker, waiting reason, recent runs, output tails and exit codes. **Rotate token** invalidates the previous credential. **Release** revokes access immediately, waits for running work to stop and scrubs storage before allowing reassignment.

The API base is `https://api.sankalpjha.dev/__poolctl/api`. Supply credentials via a secret manager or private environment. All paths below are relative to that base.

| Request | Credential | Result |
| --- | --- | --- |
| `POST /workspaces` with `{"name":"parser-build","architecture":"arm64"}` | Operator or enrolled requester | Workspace ID and scoped token |
| `GET /workspaces` | Operator | Reservations, latest run state and queue |
| `GET /workspaces/{id}` | Operator or workspace | Placement, run history, recent output and cleanup state |
| `POST /workspaces/{id}/runs` with `{"id":"build-1","command":"make test"}` | Operator or workspace | Queued detached run. Retry the same ID and command after a lost response |
| `POST /workspaces/{id}/pause` | Operator or workspace | Stop active command and retain files |
| `PUT` or `GET /workspaces/{id}/files?path=project/source.c` | Operator or workspace | Upload or download one regular file during a running allocation |
| `POST /workspaces/{id}/token` | Operator | Rotate credential |
| `DELETE /workspaces/{id}` | Operator or workspace | Revoke and queue cleanup. Poll as operator until the record disappears |

For example, a local agent can stage a source archive, disconnect through the build, and fetch the result. Set `WS` to the workspace API URL including its ID. Use `GET "$WS"` to check state between commands.

```sh
curl -fsS -H "Authorization: Bearer $WS_TOKEN" -H 'Content-Type: application/json' \
  -d '{"id":"stage","command":"sleep 900"}' "$WS/runs"
# Once runs[-1].phase is running, upload up to 4 MiB per file.
curl -fsS -H "Authorization: Bearer $WS_TOKEN" --upload-file source.tar.gz \
  "$WS/files?path=source.tar.gz"
curl -fsS -X POST -H "Authorization: Bearer $WS_TOKEN" "$WS/pause"
# Wait for stage to reach paused. The new run can outlive this client.
curl -fsS -H "Authorization: Bearer $WS_TOKEN" -H 'Content-Type: application/json' \
  -d '{"id":"build-1","command":"tar xzf source.tar.gz && make test >build.log 2>&1"}' "$WS/runs"
curl -fsS -H "Authorization: Bearer $WS_TOKEN" "$WS"
# After build-1 finishes, start another transfer window for the saved log.
curl -fsS -H "Authorization: Bearer $WS_TOKEN" -H 'Content-Type: application/json' \
  -d '{"id":"collect","command":"sleep 300"}' "$WS/runs"
# Wait for collect to be running.
curl -fsS -H "Authorization: Bearer $WS_TOKEN" "$WS/files?path=build.log" -o build.log
# Explicitly discard the workspace when finished.
curl -fsS -X DELETE -H "Authorization: Bearer $WS_TOKEN" "$WS"
```

File transfers run as the workspace user and replace uploads atomically. Split larger artifacts into chunks in the workspace. Runtime networking is disabled. Upload source and dependencies or include the required toolchain in the enrolled image. An agent that requires an external model API can orchestrate remote commands from its own connected runtime. Offline binaries and build scripts can run entirely on the worker.

One command can be active per workspace. The scheduler retains the most recent 16 runs and a deduplication receipt for each of up to 4,096 run IDs per workspace. Each command is limited to 8 KiB, and each output stream returns its last 4 KiB. Up to 64 workspaces can be active or waiting. There is no idle expiry. The slot stays bound to its original worker.

## Protecting the application pool

The feature defaults off. Compute uses the separate `myprod-compute` Nomad namespace, priority 1 batch jobs and pinned worker, OS and architecture constraints. It exposes no service or public port. The scheduler reads managed app state and writes only its own ledger. It never performs app deployment or changes node eligibility, reservations, firewall rules or cluster preemption settings.

Before submission the scheduler budgets the full configured compute envelope, registered apps that can land on the worker, live non-compute allocations, and an additional allocation sized for the largest eligible app rollout. It leaves at least 500 MHz and 512 MiB for the host and respects larger configured Nomad reservations. It checks current available memory and allocation disk headroom. Nomad enforces placement, while Docker enforces hard CPU, memory and PID caps. During a run, the scheduler can stop compute when backend headroom is consumed or the worker comes under disk or memory pressure. CPU limits do not guarantee backend latency under shared I/O. Measure backend latency during the first canary before increasing the compute envelope.

The image launcher verifies a bounded slot mount and a root-owned slot directory, serializes jobs against that volume and drops to UID/GID 65534 inside a read-only inner root. The writable project directory sits on the slot filesystem. Nomad task directories, Docker sockets and worker filesystem paths are outside that root. Completed release leaves a small root-owned ID marker so a delayed old submission cannot reclaim the slot. Roll out the agent with the matching pinned compute image. The launcher uses exit 125 when the execution ID already exists. After a dispatch retry, the agent treats this reserved status as an unknown original outcome and directs the requester to inspect saved files.

If Nomad marks a scrub job dead without worker confirmation, the slot stays assigned. The operator can inspect the original worker and use **Release** again to schedule a fresh scrub.

## Enroll the first ARM64 slot

Enrollment is a separate infrastructure change. Read the deployment and node runbooks, inspect the live worker and its allocations, back up affected configuration and use a maintenance window for any required Nomad client restart. Never enroll the control plane. For an AMD64 laptop, follow the dedicated datacenter procedure below.

1. Build `compute/image` for Linux ARM64, run `compute/smoke.sh IMAGE` locally, and publish the reviewed image to a registry the worker can pull. Record its immutable manifest digest.
2. Prepare one empty, private, persistent filesystem per slot. Use a dedicated data device or a fully allocated fixed-size filesystem image. Size it at most 8 GiB, budget inodes, use `nodev,nosuid` and allow executable build outputs. Keep its root owned by root with mode 0755. Place a root-owned, mode 0444 file named `.poolctl-slot` at its root containing exactly the slot volume name and a newline. Verify the mount device, capacity and persistence with `findmnt` and `df`. Keep the underlying mountpoint empty so a failed mount cannot pass the marker check. Distinct slots must have distinct filesystems. Reserve backing capacity before enrollment so writes cannot grow into the system disk.
3. Declare a writable static host volume in the existing worker Nomad client configuration. For example, add this block **inside the worker's existing client block**. The host path is chosen by the operator.

   ```hcl
   host_volume "compute-arm-1" {
     path      = "/srv/myprod-compute/arm-1"
     read_only = false
   }
   ```

4. Verify the node is joined, ready, eligible and unreserved. Check its Nomad fingerprint, available memory, disk and existing backend requests. Verify the Docker driver permits the launcher's standard KILL (for signal forwarding), CHOWN, SYS_CHROOT, SETUID and SETGID capabilities and cleanup's DAC_OVERRIDE and FOWNER. Only the trusted launcher runs with these capabilities. Create the dedicated Nomad namespace with `nomad namespace apply myprod-compute` using operator access.
5. Put the following JSON in a root-managed config file. Set `POOLCTL_COMPUTE_CONFIG` to its absolute path in the agent environment and follow the existing Oracle binary rollout procedure. Replace the digest placeholder. Keep a single scheduler for each agent store. Linux releases its scheduler lock on process exit.

   ```json
   {
     "image": "registry.example/myprod-compute@sha256:REPLACE_WITH_REVIEWED_MANIFEST_DIGEST",
     "slots": [
       {"node":"oracle-worker-1","volume":"compute-arm-1","cpuMHz":250,"memoryMB":256}
     ]
   }
   ```

6. Verify the authenticated status capability `workspacesV1`, browser controls and unchanged backend allocations. Create one workspace and submit a small build. Disconnect, inspect output, pause, read saved files, release, and verify the next reservation gets an empty project directory. Run the deployment runbook's service, SSH, sudo, WireGuard and public smoke checks. A clientless scheduler validation cannot establish worker mount or Docker-driver compatibility.

## Recovery and rollback

The agent stores its atomic, mode-0600 records in `workspaces/` under the hosted store. Records contain token digests, queued commands, run receipts and bounded output. Protect both the ledger and the slot data. Never include secrets in a command: Nomad retains job specifications and log records until garbage collection. Release deletes workspace files; backup retention and storage-media erasure are separate operator concerns.

The scheduler reconciles a lost submission reply with the persisted job ID. If the job is missing it retries create-only registration using that same ID. The launcher claims the execution ID durably on the slot before invoking the command. Pause or release of an uncertain run waits for the original worker to lock the volume and fence the ID against delayed execution. Inspect saved files before starting a new run. If cleanup fails, the slot remains quarantined. Inspect its cleanup run, correct the mount, capacity or worker issue, and retry **Release** as operator. Preserve the original slot definition until cleanup finishes. A disconnected worker may delay release. If a node is lost permanently, recover the ledger and storage together before reassignment.

Drain compute use by releasing workspaces before removing an enrollment or downgrading the agent. Removing the environment variable disables the API and scheduler. Already submitted Nomad jobs keep their own lifecycle and need operator reconciliation if the feature is disabled prematurely.

See [Oracle agent deployment](deployment.md), [node operations](agent-runbook.md) and [worker reservations](reserved-worker-context.md).

## Local verification

From the repository root run `go test -race ./...`, `go vet ./...`, `docker build -t myprod-compute:test compute/image`, `compute/smoke.sh myprod-compute:test` and `compute/nomad-smoke.sh`. The image smoke builds and executes a C program across separate containers, exercises file transfer and checks stale-lease rejection. The Nomad smoke submits both job types to the repository-pinned server in a disposable, clientless cluster. Neither smoke uses Oracle credentials.

A local ARM64 VM canary also exercised the complete path with Nomad 2.0.4, Docker, the hosted-agent HTTP handlers and a separate HTTP backend allocation. It uploaded C source through the scoped API, stopped the staging run, compiled and executed the program in a new allocation, fetched its saved result, and released the workspace. A second workspace reused the same slot and verified that the original source, executable and result were absent. The backend returned HTTP 200 during compute and retained its original allocation ID after both releases.

## One-time access for an autonomous agent

The dashboard advertises `/llms.txt` and `/compute-agent.txt`. An agent can follow the public compute contract once it has a private identity. Set up one requester per agent. The requester can acquire one outstanding workspace and retry the same name and architecture to recover its scoped token until rotation. After rotation, reacquisition returns 409. Ask the operator for access or wait for release and archival. It cannot list other tasks, rotate credentials or operate a worker. A release in progress counts against its limit.

Generate the secret once on the machine that will hold it. The following command creates a new private file and prints only its digest.

```sh
python3 - <<'PY'
import hashlib, os, secrets
key = "wc1_" + secrets.token_hex(32)
with os.fdopen(os.open("compute-requester.key", os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as f:
    f.write(key + "\n")
print(hashlib.sha256(key.encode()).hexdigest())
PY
```

Add `"agentKeys":{"build-agent":"<printed digest>"}` to the existing compute JSON. Restart the control agent using the deployment runbook. Give the requester secret to the agent runtime as `MYPROD_COMPUTE_KEY`, or store it with mode `0600` at `~/.config/myprod/build-agent.key` on a provisioned workstation. Agents can discover the workstation key path from the dashboard's public compute instructions. Use a separate environment-provided key for each agent that needs its own concurrent reservation. A private SSH gateway can also hold a requester secret. Removing its digest and restarting disables future acquisitions. Release or rotate any outstanding workspace token separately.

For SSH acquisition, use an existing private gateway reachable independently of the laptop. Install `compute/ssh-reserve.py` root-owned at `/usr/local/libexec/myprod-ssh-reserve.py`. Give the dedicated gateway account read access to its requester secret. Install **only the agent's public key** as a restricted forced command on that account:

```text
restrict,command="/usr/bin/python3 -I /usr/local/libexec/myprod-ssh-reserve.py /etc/myprod/build-agent.key" ssh-ed25519 REPLACE_WITH_AGENT_PUBLIC_KEY
```

Use a dedicated account with key-only login, no sudo, no Docker access, and operator-owned SSH configuration. Configure the client alias `myprod-compute` with that private gateway, account, identity and pinned host key. The agent runs `ssh -T myprod-compute reserve amd64 project-build`. The gateway returns a workspace credential through SSH and the agent uses the scoped HTTPS API for runs and files. Keep stdout private. The dashboard URL remains the discovery address. No SSH service is added to Vercel or to workspace containers.

The operator panel shows active reservations, requesting identity, architecture, worker, resource envelope, recent output and timestamped transitions. The store keeps 48 events per workspace and 64 released summaries. Release history excludes command bodies, credentials and output.

## Intermittent CachyOS AMD64 worker

Use a small Linux VM on the laptop if it already hosts other services. Give that VM a fixed CPU, memory and disk ceiling and start it manually for the first canary. Its storage must survive guest or host reboots. The node can remain offline until power and connectivity return.

1. Establish a bidirectional private route to the existing Nomad control plane and its advertised address. Use the pool's private WireGuard overlay with an outbound peer behind home NAT, or a reviewed private routed alternative. A Tailscale SSH alias establishes operator access only. Keep Nomad and worker HTTP ports private.
2. Enroll the Linux guest as a client-only worker with a stable node name and persistent Nomad data directory. Set its Nomad **datacenter to `myprod-compute`** before first registration. Existing backend jobs target `pool`. The ordinary worker bootstrap targets that application datacenter and is unsuitable unchanged. Verify private TLS/ACL configuration, node registration, Docker, disk mounts and that the node hosts zero application allocations.
3. Prepare an independent, bounded slot filesystem and marker using the enrollment procedure above. Publish the updated launcher as a multi-platform OCI index for linux/arm64 and linux/amd64. Use the index digest in the compute config. Keep existing leased slot definitions stable until cleanup.
4. Append an entry like the following, using measured host capacity to choose its limits. `hostMemoryReserveMB` also applies to live memory admission and pressure checks. It uses guest telemetry. With one 512 MiB slot and the 512 MiB minimum reserve, the guest must report at least 1,024 MiB available for admission. Baseline CachyOS after any BIOS change and measure host pressure and existing services during a real build. A dedicated compute-datacenter guest can be enrolled through the slot configuration without registering it as an application worker.

   ```json
   {"node":"cachyos-compute","architecture":"amd64","volume":"compute-x86-1",
    "cpuMHz":500,"memoryMB":512,"hostCPUReserveMHz":1000,"hostMemoryReserveMB":512}
   ```

5. Test a checkpointed build, drop the **guest's** network temporarily during a disposable run, then reconnect. Verify original placement, saved files, exit evidence, deferred cleanup, clean reuse and sustained health of the laptop's other services before increasing limits.

New AMD64 requests wait for an eligible AMD64 slot. Existing workspaces keep their original disk. The Nomad disconnect policy requests a 24-hour reconnection window and retains the original allocation. A durable on-volume job ID claim prevents executing the same user command twice across allocation replacements. A power loss can interrupt an in-flight build. On a lost run, inspect checkpoints and use a fresh run ID for a deliberate retry. A release requested during downtime revokes access immediately and completes after storage cleanup on the original worker.

### Recover the context of an interrupted task

An agent holding the workspace token can reconnect to `GET /workspaces/{workspace}/runs/{id}`. It gets the latest persisted scheduler observation, waiting reason and start of the current blockage, captured output tails, available exit evidence, and a recommended action. Resource admission failures apply to the original run ID, including before allocation. An offline worker can leave the last confirmed phase as running. The blocker explains why execution can no longer be observed.

After two minutes with the same blocker, or 90 seconds without a scheduler check on active work, the report asks the agent to report the blocker and stop polling. This advisory leaves both the command and files intact. A terminal report asks the agent to inspect or collect results. A missing Nomad record cannot establish whether the command succeeded. Reports retain the last captured output when log retrieval fails. Detailed lookup covers the most recent 16 runs. Older run IDs with retained receipts return HTTP 410. Release revokes access and the operator history retains lifecycle events.
