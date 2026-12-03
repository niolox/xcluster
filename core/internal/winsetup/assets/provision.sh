#!/bin/sh
# Prepares the Metaflare WSL distribution (Alpine): Podman (rootful) and the
# metaflared binary. Runs as root; safe to run again (updates packages).
set -eu
BIN_SRC="$1"
RUN_SRC="$2"

cat > /etc/apk/repositories <<REPOS
https://dl-cdn.alpinelinux.org/alpine/latest-stable/main
https://dl-cdn.alpinelinux.org/alpine/latest-stable/community
REPOS
apk update
apk upgrade
apk add podman crun netavark aardvark-dns iptables ip6tables ca-certificates tzdata

# Image names in the catalog are Docker Hub short names (mariadb:11.4).
mkdir -p /etc/containers/registries.conf.d
cat > /etc/containers/registries.conf.d/metaflare.conf <<CONF
unqualified-search-registries = ["docker.io"]
short-name-mode = "permissive"
CONF

# Without systemd: plain cgroups and file-based event log.
mkdir -p /etc/containers/containers.conf.d
cat > /etc/containers/containers.conf.d/metaflare.conf <<CONF
[engine]
cgroup_manager = "cgroupfs"
events_logger = "file"
CONF

# No systemd in this distribution; the Windows starter runs run.sh.
cat > /etc/wsl.conf <<CONF
[boot]
systemd=false
[user]
default=root
[interop]
appendWindowsPath=false
CONF

install -m 0755 "$BIN_SRC" /usr/local/bin/metaflared
mkdir -p /usr/local/lib/metaflare /var/lib/metaflare
install -m 0755 "$RUN_SRC" /usr/local/lib/metaflare/run.sh
echo "provisioned: $(podman --version), $(metaflared -version)"
