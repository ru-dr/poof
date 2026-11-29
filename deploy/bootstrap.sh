#!/usr/bin/env bash
# one-time setup for a fresh ubuntu 24.04 vps. run as root:
#   ssh -p 22022 root@IP 'bash -s' < deploy/bootstrap.sh
# result: a "poof" user with your ssh key and docker, root and password logins off, a firewall that only
# lets ssh in (the site arrives through the cloudflare tunnel, which dials out), automatic security updates, 1 GB swap.
set -euo pipefail
SSH_PORT="${SSH_PORT:-22022}"
export DEBIAN_FRONTEND=noninteractive

echo "== packages"
apt-get update -q
apt-get -yq upgrade
apt-get -yq install ca-certificates curl ufw unattended-upgrades

echo "== deploy user (same ssh key as root)"
id poof >/dev/null 2>&1 || adduser --disabled-password --gecos "" poof
install -d -m 700 -o poof -g poof /home/poof/.ssh
install -m 600 -o poof -g poof /root/.ssh/authorized_keys /home/poof/.ssh/authorized_keys
echo "poof ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/poof && chmod 440 /etc/sudoers.d/poof

echo "== ssh: keys only, no root (sorts before the host's 00-custom.conf; sshd keeps the first value it reads)"
rm -f /etc/ssh/sshd_config.d/10-poof.conf
cat > /etc/ssh/sshd_config.d/00-0-poof.conf <<EOF
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
EOF
sshd -t
systemctl reload ssh

echo "== firewall: ssh only"
ufw default deny incoming
ufw default allow outgoing
ufw allow "${SSH_PORT}/tcp"
ufw --force enable

echo "== automatic security updates"
dpkg-reconfigure -fnoninteractive unattended-upgrades

echo "== 1 GB swap"
if ! swapon --show | grep -q /swapfile; then
  fallocate -l 1G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile
  echo "/swapfile none swap sw 0 0" >> /etc/fstab
fi
sysctl -w vm.swappiness=10 >/dev/null && echo "vm.swappiness=10" > /etc/sysctl.d/99-poof.conf

echo "== docker (official repo)"
if ! command -v docker >/dev/null; then
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
    > /etc/apt/sources.list.d/docker.list
  apt-get update -q
  apt-get -yq install docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
fi
usermod -aG docker poof
systemctl enable --now docker

echo "== done. log in as: ssh -p ${SSH_PORT} poof@<ip>"
