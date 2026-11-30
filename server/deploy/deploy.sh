#!/bin/bash
# Build on the Mac for the Pi and install it there. Usage: server/deploy/deploy.sh
# Rollback: ssh to the Pi and run  sudo /opt/frames/rollback.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# the Pi, the keys and the public hostname live in site.env (gitignored; see site.env.example)
[ -f "$here/site.env" ] || { echo "copy $here/site.env.example to site.env and fill it in" >&2; exit 1; }
# shellcheck source=/dev/null
. "$here/site.env"
: "${PI:?}" "${SSH_KEY:?}" "${SSH_KNOWN_HOSTS:?}" "${PUBLIC_HOST:?}" "${TUNNEL_ID:?}"
SSH=(ssh -4 -i "$SSH_KEY" -o UserKnownHostsFile="$SSH_KNOWN_HOSTS" -o BatchMode=yes -o ConnectTimeout=10)
SCP=(scp -4 -i "$SSH_KEY" -o UserKnownHostsFile="$SSH_KNOWN_HOSTS" -o BatchMode=yes -o ConnectTimeout=10)

out=$(mktemp -d)
(cd "$here/.." && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$out/frames" .)
cp "$here"/install.sh "$here"/rollback.sh "$here"/*.service "$out/"
sed -e "s/@TUNNEL_ID@/$TUNNEL_ID/" -e "s/@PUBLIC_HOST@/$PUBLIC_HOST/" "$here/cloudflared.yml.in" | grep -v '^# Template' > "$out/cloudflared.yml"
"${SSH[@]}" "$PI" 'rm -rf /tmp/frames-deploy && mkdir -p /tmp/frames-deploy'
"${SCP[@]}" -q "$out"/* "$PI:/tmp/frames-deploy/"
"${SSH[@]}" "$PI" "sudo PUBLIC_HOST=$PUBLIC_HOST TUNNEL_ID=$TUNNEL_ID bash /tmp/frames-deploy/install.sh" && "${SSH[@]}" "$PI" 'sudo install -m 0755 /tmp/frames-deploy/rollback.sh /opt/frames/rollback.sh && rm -rf /tmp/frames-deploy'
rm -rf "$out"
