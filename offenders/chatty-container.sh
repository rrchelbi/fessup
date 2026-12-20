#!/bin/sh
# Prints to stdout from a Docker container with no log size limit, so dockerd
# fills the container's log under /var/lib/docker/containers. Prints that log.
set -eu
name=${FESSUP_OFFENDER:-fessup-offender}
docker run -d --name "$name" --log-driver json-file alpine:3 \
	sh -c 'while :; do echo "chatty container: nothing to say, said often"; sleep 0.05; done' >/dev/null
docker inspect --format '{{.LogPath}}' "$name"
echo "Stop it with: docker rm -f $name" >&2
