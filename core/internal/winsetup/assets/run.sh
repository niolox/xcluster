#!/bin/sh
# Runs inside the Metaflare WSL distribution: Podman API service plus
# metaflared. The Windows starter keeps this process alive; WSL stops the
# distribution when it exits.
set -u
SOCK=/run/podman/podman.sock

# Containers need shared mounts and cgroup v2; WSL without systemd sets
# neither up.
mount --make-rshared / 2>/dev/null || true
if ! grep -q cgroup2 /proc/mounts; then
	mkdir -p /sys/fs/cgroup
	mount -t cgroup2 cgroup2 /sys/fs/cgroup 2>/dev/null || true
fi
mkdir -p /run/podman
rm -f "$SOCK"

podman system service --time=0 "unix://$SOCK" &
PODMAN=$!
trap 'kill $PODMAN 2>/dev/null' EXIT INT TERM
i=0
while [ ! -S "$SOCK" ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done

# Containers with restart policy "unless-stopped" come back after a reboot.
podman start --all --filter restart-policy=unless-stopped >/dev/null 2>&1 || true

metaflared -engine "$SOCK" -data /var/lib/metaflare
