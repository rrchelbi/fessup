#!/bin/sh
# Runs a system service that prints 1 KiB lines to the journal, about
# 250 KiB/s, so that it is the one logging most even on a busy machine. In
# batches of 40 a sleep, since starting sleep for each line would slow it
# down to a few dozen lines a second. At 240 lines a second it stays under
# journald's default rate limit, 10,000 lines in 30s, for 40s. Needs root.
set -eu
name=${FESSUP_OFFENDER:-fessup-offender}
line=$(printf 'chatty service %.0s' $(seq 70))
systemd-run --collect --unit "$name" sh -c \
	"while :; do i=0; while [ \$i -lt 40 ]; do echo '$line'; i=\$((i+1)); done; sleep 0.1; done"
echo "Stop it with: systemctl stop $name"
