#!/bin/sh
# Deletes its log but keeps writing to it: the space is only freed when the
# process exits. fessup --deleted finds it.
set -eu
log=${1:?usage: deleter.sh <file>}
exec 3>>"$log"
rm -- "$log"
while :; do
	echo "deleted line" >&3
	sleep 0.1
done
