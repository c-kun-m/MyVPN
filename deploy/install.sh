#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
umask 022

fail() { printf 'NPV: %s\n' "$*" >&2; exit 1; }
bundle=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
usage() {
    printf '%s\n' "Usage: sudo bash install.sh (--domain vpn.example.com | --ip PUBLIC_IPV4) [--admin-email user@example.com]" \
        "       bash install.sh --check-package"
}

if [[ ${1:-} == --check-package && $# -eq 1 ]]; then
    (cd "$bundle" && sha256sum --strict --check --quiet SHA256SUMS)
    printf '%s\n' 'Package integrity verified.'
    exit
fi
domain='' admin_email='' ip_mode=0
while (( $# )); do
    case "$1" in
        --domain|--ip)
            [[ $# -ge 2 && -z $domain ]] || fail 'provide exactly one domain or IPv4 address'
            if [[ $1 == --ip ]]; then ip_mode=1; fi
            domain=$2
            shift 2 ;;
        --admin-email) [[ $# -ge 2 ]] || fail 'missing admin email'; admin_email=$2; shift 2 ;;
        --help|-h) usage; exit ;;
        *) usage; fail 'unknown option' ;;
    esac
done
if (( ip_mode )); then
    python3 - "$domain" <<'PY'
import ipaddress, sys
try:
    address = ipaddress.IPv4Address(sys.argv[1])
except ValueError:
    sys.exit("NPV: --ip needs a public IPv4 address")
if not address.is_global or address.is_multicast or str(address) != sys.argv[1]:
    sys.exit("NPV: --ip needs a public IPv4 address")
PY
else
    [[ ${#domain} -le 253 && $domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]] ||
        fail 'use a lowercase DNS hostname, without https:// or a port'
fi
if [[ -n $admin_email ]]; then
    [[ ${#admin_email} -le 254 && $admin_email == *@*.* && $admin_email != *[[:space:]]* ]] || fail 'invalid administrator email'
    [[ -t 0 ]] || fail 'creating an administrator requires a terminal'
fi
[[ $EUID -eq 0 ]] || fail 'run the installer with sudo'
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || fail 'this bundle is for Linux x86-64'
[[ -r /etc/os-release ]] || fail 'cannot identify the operating system'
# shellcheck source=/dev/null
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]] || fail 'this installer targets Ubuntu 24.04 LTS'
[[ -d /run/systemd/system ]] || fail 'systemd must be running'
(cd "$bundle" && sha256sum --strict --check --quiet SHA256SUMS)

system_path=/usr/local/libexec/npv
new_install=0
if [[ -f /etc/npv/domain ]]; then
    [[ $(< /etc/npv/domain) == "$domain" ]] || fail 'this installation belongs to a different server address'
else
    new_install=1
    [[ ! -e /etc/npv && ! -e "$system_path" && ! -e /etc/wireguard/npv0.conf ]] || fail 'NPV paths already exist'
    [[ ! -e /etc/sysctl.d/91-npv.conf && ! -e /opt/npv ]] || fail 'NPV paths already exist'
    ! dpkg-query -W -f='${db:Status-Status}\n' caddy 2>/dev/null | grep -qx installed || fail 'Caddy is already installed; use a fresh VM'
    ! ip link show npv0 >/dev/null 2>&1 || fail 'interface npv0 already exists'
    ! getent group npv >/dev/null || fail 'group npv already exists'
    ! id npv-api >/dev/null 2>&1 || fail 'user npv-api already exists'
    ! id npv-gateway >/dev/null 2>&1 || fail 'user npv-gateway already exists'
    for name in npv-api npv-gateway npv-edge; do
        [[ ! -e /etc/systemd/system/$name.service ]] || fail "unit $name already exists"
    done
    for port in 80 443 5173 8080; do
        [[ -z $(ss -H -lnt "sport = :$port") ]] || fail "TCP $port is already in use"
    done
    [[ -z $(ss -H -lnu 'sport = :51820') ]] || fail 'UDP 51820 is already in use'
fi

interface_for() {
    ip "$1" route get "$2" | awk 'NR==1 {for(i=1;i<NF;i++) if($i=="dev") {print $(i+1); exit}}'
}
wan4=$(interface_for -4 1.1.1.1) || fail 'IPv4 default route is required'
wan6=$(interface_for -6 2606:4700:4700::1111) || fail 'enable public IPv6 and its default route in Vultr before installing'
for iface in "$wan4" "$wan6"; do
    [[ $iface =~ ^[a-zA-Z0-9_-]{1,15}$ && $iface != npv0 ]] || fail 'cannot identify the uplink'
done
ip -o -6 address show dev "$wan6" scope global | awk '$4 ~ /^[23]/ { found=1 } END { exit !found }' ||
    fail 'the IPv6 uplink does not have a public IPv6 address'
if command -v ufw >/dev/null && ufw status | grep -qx 'Status: active'; then
    grep -qiE '^IPV6=yes$' /etc/default/ufw || fail 'enable IPv6 in the existing UFW firewall before installing'
    ufw_active=1
else
    ufw_active=0
fi

install -d -m 0755 /etc/npv
printf '%s\n' "$domain" >/etc/npv/domain
if (( new_install )) || [[ ! -x /usr/bin/caddy || ! -x /usr/bin/wg || ! -x /usr/sbin/nft ]]; then
    apt-get update
    if (( ip_mode )); then
        # Ubuntu 24.04's Caddy predates ACME profiles for short-lived IP certificates.
        DEBIAN_FRONTEND=noninteractive apt-get install -y ca-certificates curl gpg
        keyring=/usr/share/keyrings/npv-caddy.gpg
        key_tmp=$(mktemp)
        trap 'rm -f "$key_tmp"' EXIT
        curl -fsSL https://dl.cloudsmith.io/public/caddy/stable/gpg.key | gpg --dearmor >"$key_tmp"
        fingerprint=$(gpg --show-keys --with-colons "$key_tmp" | awk -F: '$1=="fpr" && !seen++ {print $10}')
        [[ $fingerprint == 65760C51EDEA2017CEA2CA15155B6D79CA56EA34 ]] || fail 'unexpected Caddy repository key'
        install -m 0644 "$key_tmp" "$keyring"
        echo "deb [signed-by=$keyring] https://dl.cloudsmith.io/public/caddy/stable/deb/debian any-version main" >/etc/apt/sources.list.d/npv-caddy.list
        apt-get update
    fi
    DEBIAN_FRONTEND=noninteractive apt-get install -y ca-certificates curl wireguard-tools nftables caddy
fi
# This instance's Caddy runs under its own unit and Caddyfile.
systemctl disable --now caddy.service

getent group npv >/dev/null || groupadd --system npv
for name in npv-api npv-gateway; do
    id "$name" >/dev/null 2>&1 || useradd --system --gid npv --no-create-home --shell /usr/sbin/nologin "$name"
done
install -d -m 0755 "$system_path" /opt/npv/web /opt/npv/public
sed "s/@NPV_HOST@/$domain/g" "$bundle/connect.html" >/opt/npv/public/index.html
install -m 0755 "$bundle/npv-control" "$system_path/npv-control"
cp -r -- "$bundle/web/." /opt/npv/web/
chmod -R a=rX,u+w /opt/npv/web
for name in npv-api npv-gateway npv-edge; do
    install -m 0644 "$bundle/$name.service" "/etc/systemd/system/$name.service"
done
install -d -o root -g root -m 0700 /etc/wireguard
if [[ ! -s /etc/wireguard/npv0.key ]]; then
    [[ ! -e /etc/wireguard/npv0.key ]] || fail 'existing WireGuard key is empty'
    (umask 077; set -o noclobber; wg genkey >/etc/wireguard/npv0.key)
fi
wg pubkey </etc/wireguard/npv0.key >/etc/npv/server.pub
chmod 0644 /etc/npv/server.pub
install -m 0600 /dev/null /etc/wireguard/npv0.conf
cat >/etc/wireguard/npv0.conf <<'WG'
[Interface]
Address = 10.77.0.1/24, fd77::1/64
ListenPort = 51820
PostUp = wg set %i private-key /etc/wireguard/npv0.key
PostUp = /usr/sbin/nft -f /etc/npv/firewall.nft
PostDown = /usr/sbin/nft delete table inet npv_gateway
WG
printf 'NPV_DOMAIN=%s\n' "$domain" >/etc/npv/api.env

cat >/etc/npv/firewall.nft <<NFT
add table inet npv_gateway
delete table inet npv_gateway
table inet npv_gateway {
    chain input {
        type filter hook input priority -5; policy accept;
        iifname "npv0" tcp dport 443 accept
        iifname "npv0" drop
    }
    chain forward {
        type filter hook forward priority -5; policy accept;
        iifname "npv0" ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/4, 240.0.0.0/4 } drop
        iifname "npv0" ip6 daddr != 2000::/3 drop
        iifname "npv0" oifname "$wan4" ip saddr 10.77.0.0/24 accept
        iifname "npv0" oifname "$wan6" ip6 saddr fd77::/64 accept
        iifname "npv0" drop
        oifname "npv0" ct state established,related accept
        oifname "npv0" drop
    }
    chain postrouting {
        type nat hook postrouting priority srcnat; policy accept;
        iifname "npv0" oifname "$wan4" ip saddr 10.77.0.0/24 masquerade
        iifname "npv0" oifname "$wan6" ip6 saddr fd77::/64 masquerade
    }
}
NFT
nft --check --file /etc/npv/firewall.nft

cat >/etc/sysctl.d/91-npv.conf <<SYSCTL
net.ipv6.conf.$wan6.accept_ra = 2
net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1
SYSCTL

tls_defaults=''
tls_policy=''
if (( ip_mode )); then
    tls_defaults="default_sni $domain"
    tls_policy='tls {
        issuer acme {
            dir https://acme-v02.api.letsencrypt.org/directory
            profile shortlived
        }
    }'
fi
cat >/etc/npv/Caddyfile <<CADDY
{
    admin off
    $tls_defaults
}

https://$domain {
    $tls_policy
    handle / {
        root * /opt/npv/public
        header {
            X-Content-Type-Options nosniff
            Content-Security-Policy "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
        }
        file_server
    }
    redir /admin /admin/ 308
    handle_path /admin/* {
        root * /opt/npv/web
        header {
            Cache-Control "no-store"
            X-Content-Type-Options nosniff
            Referrer-Policy no-referrer
            Content-Security-Policy "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
        }
        file_server
    }
    handle /api/admin/setup {
        respond 404
    }
    @api path /api/v1/* /api/admin/*
    handle @api {
        reverse_proxy 127.0.0.1:8080 {
            header_up X-NPV-Client-IP {http.request.remote.host}
        }
    }
    respond 404
}

http://127.0.0.1:5173 {
    bind 127.0.0.1
    header {
        Cache-Control no-store
        X-Frame-Options DENY
        Content-Security-Policy "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
    }
    handle /api/admin/* {
        reverse_proxy 127.0.0.1:8080
    }
    handle /lab {
        respond 404
    }
    handle {
        root * /opt/npv/web
        file_server
    }
}
CADDY
install -d -o caddy -g caddy -m 0700 /var/lib/npv-edge
runuser -u caddy -- env HOME=/var/lib/npv-edge caddy validate --config /etc/npv/Caddyfile --adapter caddyfile

if (( ufw_active )); then
    ufw allow 51820/udp comment 'NPV WireGuard'
    ufw allow 80/tcp comment 'NPV TLS issuance'
    ufw allow 443/tcp comment 'NPV API'
    ufw route allow in on npv0 out on "$wan4" from 10.77.0.0/24 comment 'NPV IPv4 egress'
    ufw route allow in on npv0 out on "$wan6" from fd77::/64 comment 'NPV IPv6 egress'
fi

sysctl --load /etc/sysctl.d/91-npv.conf
systemctl daemon-reload
systemctl enable --now wg-quick@npv0.service
nft --file /etc/npv/firewall.nft
systemctl enable npv-gateway.service npv-api.service npv-edge.service
systemctl restart npv-gateway.service npv-api.service npv-edge.service
health=''
for attempt in {1..30}; do
    if health=$(curl --silent --fail --noproxy '*' --max-time 1 http://127.0.0.1:8080/api/health) && [[ $health == *'"mode":"wireguard"'* ]]; then
        break
    fi
    sleep 1
done
[[ $health == *'"mode":"wireguard"'* ]] || fail 'API did not become ready; see journalctl -u npv-api -u npv-gateway'
[[ -S /run/npv-gateway/peers.sock ]] || fail 'the WireGuard registration socket is missing'
[[ $(wg show npv0 public-key) == "$(< /etc/npv/server.pub)" && $(wg show npv0 listen-port) == 51820 ]] ||
    fail 'WireGuard key or listen port did not match'

if [[ -n $admin_email ]]; then
    runuser -u npv-api -- "$system_path/npv-control" create-admin --db /var/lib/npv-api/npv.sqlite --email "$admin_email"
fi
printf '\nApp server: https://%s\n' "$domain"
printf '%s\n' 'WireGuard UDP: 51820' "Admin approval: https://$domain/admin/"
for attempt in {1..30}; do
    code=$(curl --silent --noproxy '*' --max-time 5 -o /dev/null -w '%{http_code}' "https://$domain/api/v1/devices" || true)
    if [[ $code == 401 ]]; then
        printf '%s\n' 'HTTPS API is ready.'
        exit 0
    fi
    sleep 2
done
fail 'HTTPS still needs verification. Check the server address, inbound TCP 80/443 and journalctl -u npv-edge.'
