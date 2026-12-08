FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends nfs-ganesha nfs-ganesha-vfs dbus rpcbind && rm -rf /var/lib/apt/lists/*
COPY deploy/nfs/ganesha.conf /etc/ganesha/ganesha.conf
COPY deploy/nfs/start.sh /usr/local/bin/start-nfs
ENTRYPOINT ["/bin/sh", "/usr/local/bin/start-nfs"]
