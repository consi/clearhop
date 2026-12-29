#!/bin/sh
set -e
if [ "$1" != configure ]; then exit 0; fi
home=/var/lib/clearhop
if ! getent passwd clearhop >/dev/null; then
	adduser --system --group --quiet --home "$home" --shell /bin/bash --gecos "Clearhop" clearhop
fi
install -d -o clearhop -g clearhop -m 0755 "$home"
# "sudo -iu clearhop" then uses the same data as the server
if [ ! -e "$home/.profile" ]; then
	echo "export CLEARHOP_DATA=$home" >"$home/.profile"
	chown clearhop:clearhop "$home/.profile"
fi
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	if [ -z "$2" ]; then
		systemctl enable --now clearhop.service
	else
		systemctl try-restart clearhop.service
	fi
fi
