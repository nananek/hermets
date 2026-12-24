#!/bin/sh
# Example bubblewrap sandbox for running an agent command with shared network.
# Keep --share-net so the nftables egress policy and gatekeeper proxy still apply.
set -eu
exec bwrap \
  --unshare-all \
  --share-net \
  --die-with-parent \
  --ro-bind /usr /usr \
  --ro-bind /etc /etc \
  --bind "$HOME" "$HOME" \
  --proc /proc \
  --dev /dev \
  --tmpfs /tmp \
  "$@"
