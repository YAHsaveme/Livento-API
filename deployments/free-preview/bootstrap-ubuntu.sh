#!/usr/bin/env bash
set -Eeuo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  exec sudo --preserve-env=DEBIAN_FRONTEND bash "$0" "$@"
fi

if [[ ! -r /etc/os-release ]]; then
  echo "Unable to identify the operating system." >&2
  exit 1
fi

# shellcheck disable=SC1091
source /etc/os-release
if [[ "${ID:-}" != "ubuntu" ]]; then
  echo "This bootstrap supports Ubuntu only. Selected OS: ${ID:-unknown}." >&2
  exit 1
fi

deploy_user="${SUDO_USER:-ubuntu}"
if ! id "${deploy_user}" >/dev/null 2>&1; then
  echo "Deployment user '${deploy_user}' does not exist." >&2
  exit 1
fi

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y \
  ca-certificates \
  curl \
  fail2ban \
  gnupg \
  openssl \
  rsync \
  unattended-upgrades \
  ufw

install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/ubuntu/gpg \
  | gpg --dearmor --yes -o /etc/apt/keyrings/docker.gpg
chmod a+r /etc/apt/keyrings/docker.gpg

arch="$(dpkg --print-architecture)"
codename="${VERSION_CODENAME:?Ubuntu VERSION_CODENAME is missing}"
printf '%s\n' \
  "deb [arch=${arch} signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/ubuntu ${codename} stable" \
  > /etc/apt/sources.list.d/docker.list

apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
systemctl enable --now docker
usermod -aG docker "${deploy_user}"

install -d -m 0750 -o "${deploy_user}" -g "${deploy_user}" /opt/livento

ufw default deny incoming
ufw default allow outgoing
ufw allow OpenSSH
ufw allow 80/tcp
ufw allow 443/tcp
ufw allow 443/udp
ufw allow 7881/tcp
ufw allow 7882/udp
ufw --force enable

systemctl enable --now fail2ban
dpkg-reconfigure -f noninteractive unattended-upgrades

echo "Ubuntu host bootstrap completed."
echo "Log out and reconnect so user '${deploy_user}' receives Docker group membership."
echo "Oracle Cloud must also allow TCP 22/80/443/7881 and UDP 443/7882 in its VCN ingress rules."
