#!/bin/sh
# Run from the repository root. This server has no network, worker or host mounts.
set -eu
container=myprod-workspace-contract-test
id=$(docker run -d --rm --name "$container" --network none --entrypoint /bin/sh hashicorp/nomad:2.0.4 -c '
  echo "advertise { http = \"127.0.0.1\" rpc = \"127.0.0.1\" serf = \"127.0.0.1\" }" >/tmp/loopback.hcl
  exec nomad agent -config=/tmp/loopback.hcl -server -bootstrap-expect=1 -bind=127.0.0.1 -data-dir=/tmp/test-nomad')
trap 'docker stop "$id" >/dev/null' EXIT
attempt=0
until docker exec "$id" nomad namespace apply myprod-compute >/dev/null 2>&1; do
  attempt=$((attempt+1))
  test "$attempt" -lt 20 || exit 1
  sleep 1
done
POOLCTL_LOCAL_NOMAD_TEST=1 go test -count=1 ./internal/agent -run TestWorkspaceNomadRegistration
