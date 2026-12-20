#!/bin/sh
# Each line comes from a new process that writes once and exits, too quickly
# for a scan to see. fessup --watch catches it.
set -eu
log=${1:?usage: flicker.sh <file>}
while :; do
	date +%T >>"$log"
	sleep 0.2
done
