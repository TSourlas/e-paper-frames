#!/bin/bash
# Installs or updates the frames server on the Pi. Run as root from the folder that holds
# the new binary and these files (deploy.sh copies them to /tmp/frames-deploy).
#   - first run: creates the frames user, folders, settings with a random admin password,
#     the tunnel files, and the three units
#   - later runs: replace the binary and units, restart only our own units
# It never touches any other service.
set -euo pipefail
cd "$(dirname "$0")"
: "${PUBLIC_HOST:?deploy.sh passes it from site.env}" "${TUNNEL_ID:?deploy.sh passes it from site.env}"

id frames >/dev/null 2>&1 || useradd --system --home-dir /var/lib/frames --shell /usr/sbin/nologin frames
install -d -o root -g frames -m 0750 /etc/frames
install -d -o frames -g frames -m 0750 /var/lib/frames
install -d -o root -g root -m 0755 /opt/frames/bin

# keep the previous binary for rollback
if [ -f /opt/frames/bin/frames ]; then cp -p /opt/frames/bin/frames /opt/frames/bin/frames.prev; fi
install -o root -g root -m 0755 frames /opt/frames/bin/frames.new
mv /opt/frames/bin/frames.new /opt/frames/bin/frames

if [ ! -f /etc/frames/frames.env ]; then
  pw=$(head -c 12 /dev/urandom | base64 | tr -d '/+=' | cut -c1-14)
  key=$(head -c 48 /dev/urandom | base64 | tr -d '/+=\n')
  ts=$(tailscale ip -4 2>/dev/null | head -1 || true)
  admin="127.0.0.1:8471"; [ -n "$ts" ] && admin="$admin,$ts:8471"
  umask 077
  cat > /etc/frames/frames.env <<EOF
FRAMES_DATA=/var/lib/frames
FRAMES_PUBLIC_ADDR=127.0.0.1:8470
FRAMES_ADMIN_ADDRS=$admin
FRAMES_PUBLIC_URL=https://$PUBLIC_HOST
FRAMES_ADMIN_PASSWORD=$pw
FRAMES_SESSION_KEY=$key
FRAMES_RENDER_URL=http://127.0.0.1:8472
FRAMES_RENDER_ADDR=127.0.0.1:8472
FRAMES_CHROMIUM=/usr/bin/chromium
FRAMES_TZ=Europe/Athens
EOF
  chmod 0600 /etc/frames/frames.env
  echo "ADMIN PASSWORD (shown once, also in /etc/frames/frames.env): $pw"
fi

# tunnel credentials: moved from where 'cloudflared tunnel create' left them
if [ ! -f /etc/frames/tunnel.json ]; then
  src=$(ls /home/pi/.cloudflared/$TUNNEL_ID.json)
  install -o frames -g frames -m 0400 "$src" /etc/frames/tunnel.json
fi
install -o root -g frames -m 0640 cloudflared.yml /etc/frames/cloudflared.yml

for u in frames.service frames-render.service einkcontrol-tunnel.service; do
  install -o root -g root -m 0644 "$u" /etc/systemd/system/$u
done
systemctl daemon-reload
systemctl enable --now frames-render.service frames.service einkcontrol-tunnel.service >/dev/null 2>&1
systemctl restart frames-render.service frames.service
systemctl is-active einkcontrol-tunnel.service >/dev/null || systemctl restart einkcontrol-tunnel.service
sleep 2
for u in frames frames-render einkcontrol-tunnel; do printf '%-20s %s\n' "$u" "$(systemctl is-active $u)"; done
