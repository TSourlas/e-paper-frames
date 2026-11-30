#!/bin/bash
# Put the previous server binary back and restart our two units. Run as root on the Pi.
set -euo pipefail
[ -f /opt/frames/bin/frames.prev ] || { echo "no previous binary to roll back to"; exit 1; }
mv /opt/frames/bin/frames /opt/frames/bin/frames.bad
mv /opt/frames/bin/frames.prev /opt/frames/bin/frames
systemctl restart frames-render.service frames.service
for u in frames frames-render; do printf '%-14s %s\n' "$u" "$(systemctl is-active $u)"; done
