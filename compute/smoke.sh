#!/bin/sh
# Exercise the actual ARM64 launcher on a disposable, bounded Docker volume.
set -eu
image=${1:?pass the locally built workspace image}
volume=$(docker volume create --opt type=tmpfs --opt device=tmpfs --opt o=size=64m,mode=0755,exec)
keeper=""
checkpoint=""
cleanup() {
  if test -n "$checkpoint"; then docker rm -f "$checkpoint" >/dev/null; fi
  if test -n "$keeper"; then docker rm -f "$keeper" >/dev/null; fi
  docker volume rm "$volume" >/dev/null
}
trap cleanup EXIT
keeper=$(docker run -d --network none --read-only -v "$volume:/slot" --entrypoint /bin/sh "$image" -c 'echo compute-smoke >/slot/.poolctl-slot && exec sleep 300')
for i in $(seq 1 50); do
    if docker exec "$keeper" test -f /slot/.poolctl-slot; then break; fi
    sleep .1
done
docker exec "$keeper" test -f /slot/.poolctl-slot
seq=0
run() {
  seq=$((seq+1))
  command=$(printf '%s' "$2" | base64 | tr -d '\n')
  docker run --rm --network none --read-only --memory 256m --cpus .5 --pids-limit 128 --cap-drop ALL --device /dev/null:/runtime/dev/null:rw --device /dev/zero:/runtime/dev/zero:rw --device /dev/urandom:/runtime/dev/urandom:rw --cap-add KILL --cap-add CHOWN --cap-add SYS_CHROOT --cap-add SETUID --cap-add SETGID --security-opt no-new-privileges \
    -v "$volume:/runtime/workspace" "$image" run compute-smoke "$1" "$command" "${3:-smoke-$seq}"
}
run first 'set -eu; test "$(id -u)" = 65534; test ! -e /alloc; test ! -e /proc/1; echo "int main(void){return 0;}" > hello.c; cc hello.c -o hello; ./hello; echo saved > result'
run first 'test -c /dev/null && echo ok >/dev/null && python3 -c "import subprocess; subprocess.run([\"true\"], stdout=subprocess.DEVNULL, check=True)" && touch .tmp && chmod 000 .'
run first 'test "$(cat result)" = saved && ./hello'
duplicate_exit=0
run first 'echo duplicate' smoke-1 || duplicate_exit=$?
test "$duplicate_exit" -eq 125
transfer() {
  docker run --rm -i --network none --read-only --cap-drop ALL --cap-add SYS_CHROOT --cap-add SETUID --cap-add SETGID --security-opt no-new-privileges \
    -v "$volume:/runtime/workspace" --entrypoint /usr/sbin/chroot "$image" --userspec=65534:65534 --groups=65534 /runtime /usr/bin/python3 -I -S /usr/local/lib/workspace-transfer.py "$@"
}
printf source | transfer put project/source 6
test "$(transfer get project/source 0)" = source
if printf short | transfer put project/source 9; then exit 1; fi
test "$(transfer get project/source 0)" = source
if transfer get ../.lease 0; then exit 1; fi
if run second 'cat result'; then exit 1; fi
# Exercise real signal delivery while a second job tries to claim the volume.
command=$(printf '%s' 'trap "echo checkpoint > stopped; exit 0" TERM; touch ready; while :; do sleep 1; done' | base64 | tr -d '\n')
checkpoint=$(docker run -d --network none --read-only --cap-drop ALL --cap-add KILL --cap-add CHOWN --cap-add SYS_CHROOT --cap-add SETUID --cap-add SETGID \
    -v "$volume:/runtime/workspace" "$image" run compute-smoke first "$command" checkpoint-run)
for i in $(seq 1 50); do
    if docker exec "$keeper" test -f /slot/data/ready; then break; fi
    sleep .1
done
docker exec "$keeper" test -f /slot/data/ready
fence() {
    docker run --rm --network none --read-only --cap-drop ALL -v "$volume:/runtime/workspace" "$image" fence compute-smoke first "$1"
}
if fence checkpoint-run; then exit 1; fi
docker stop -t 5 "$checkpoint" >/dev/null
test "$(docker inspect -f '{{.State.ExitCode}}' "$checkpoint")" = 0
test "$(transfer get stopped 0)" = checkpoint
fence never-started
if run first 'echo delayed' never-started; then exit 1; fi
docker run --rm --network none --read-only --cap-drop ALL --cap-add DAC_OVERRIDE --cap-add FOWNER --security-opt no-new-privileges \
  -v "$volume:/runtime/workspace" "$image" scrub compute-smoke first
if run first 'echo stale'; then exit 1; fi
run second 'test ! -e result && test ! -e hello'
