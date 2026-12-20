#!/bin/sh
# Writes to a bind-mounted file from a Docker container with the restart
# policy always. It runs as you, so fessup can read its descriptors.
set -eu
log=$(realpath "${1:?usage: container.sh <file>}")
name=${FESSUP_OFFENDER:-fessup-offender}
# Create the file first: a missing bind-mount source would be created as root.
touch "$log"
docker run -d --name "$name" --restart always --user "$(id -u):$(id -g)" \
	-v "$(dirname "$log"):/logs" alpine:3 \
	sh -c "exec 3>>'/logs/$(basename "$log")'; while :; do echo container >&3; sleep 0.1; done"
echo "Stop it with: docker rm -f $name"
