#!/bin/sh
set -e
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
if [ "$1" = purge ] && [ -d /var/lib/clearhop ]; then
	echo "The map data stays in /var/lib/clearhop. Delete it if you do not need it."
fi
