#!/bin/sh
set -eu
mkdir -p /run/ganesha /var/lib/nfs/ganesha /run/rpcbind
rpcbind -w
# Reload client authorizations after the provisioner atomically replaces them.
ganesha.nfsd -F -L /dev/stdout &
server=$!
trap 'kill -TERM "$server"; wait "$server"' TERM INT
previous=$(sha256sum /state/profile/nfs-clients.conf)
while kill -0 "$server" 2>/dev/null; do
 sleep 2 & wait $! || true
 current=$(sha256sum /state/profile/nfs-clients.conf)
 if [ "$current" != "$previous" ]; then kill -HUP "$server"; previous=$current; fi
done
wait "$server"
