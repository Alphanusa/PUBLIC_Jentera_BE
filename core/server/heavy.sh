#!/bin/sh
# Runs a command when it is its turn: only so many heavy commands run on this computer at
# the same time, for all projects together. Jentera wrote this file and sets the number.
#
#   ~/.jentera/heavy COMMAND [ARGUMENT...]
#
# A running command holds the lock of one of the files 1, 2, 3, ... in heavy.d. The kernel
# frees a lock when its process ends, however that ends. The files are only read, because
# the sandbox of an agent may not write here.
dir=$HOME/.jentera/heavy.d
limit() { cat "$dir/limit-$JENTERA_ID" 2>/dev/null || echo 0; }

# What a heavy command starts belongs to it, and would wait for it forever.
[ -z "$JENTERA_HEAVY" ] && [ "$(limit)" -gt 0 ] || exec "$@"

told=
tell() { [ -n "$told" ] || echo "Jentera: menunggu giliran, pekerjaan berat lain sedang berjalan di server ini" >&2; told=1; }

# Only the first in line looks for a free place. The others wait for its lock.
exec 8<"$dir/queue" || exit
flock -n 8 || { tell; flock 8; }
while n=$(limit) && [ "$n" -gt 0 ]; do
	while [ "$n" -gt 0 ]; do
		exec 9<"$dir/$n" || exit
		flock -n 9 && break 2
		n=$((n - 1))
	done
	tell
	sleep 1
done
exec 8<&-
[ -z "$told" ] || echo "Jentera: giliran didapat" >&2

# Without the lock, which a program that stays in the background would keep.
JENTERA_HEAVY=1 "$@" 9<&-
