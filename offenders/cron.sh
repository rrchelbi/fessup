#!/bin/sh
# Adds a job to your crontab that writes for 50 seconds every minute, or
# removes it again. Only lines tagged with the marker are ever removed.
set -eu
marker="# fessup-offender"
case ${1:-} in
install)
	log=$(realpath "${2:?usage: cron.sh install <file>}")
	here=$(dirname "$(realpath "$0")")
	{ crontab -l 2>/dev/null || true
	  echo "* * * * * timeout 50 $here/steady.sh $log $marker"; } | crontab -
	echo "Installed; it starts at the next full minute. Remove it with: $0 remove"
	;;
remove)
	rest=$(crontab -l 2>/dev/null | grep -vF "$marker" || true)
	if [ -n "$rest" ]; then
		printf '%s\n' "$rest" | crontab -
	else
		crontab -r 2>/dev/null || true
	fi
	;;
*)
	echo "usage: cron.sh install <file> | cron.sh remove" >&2
	exit 2
	;;
esac
