#!/bin/sh
set -eu
umask 027
if [ "$(id -u)" = 0 ]; then
    for number in "$PUID" "$PGID"; do
        case "$number" in ''|*[!0-9]*|0*) echo 'PUID/PGID must be positive integers' >&2; exit 1;; esac
        [ "$number" -le 2147483647 ] || exit 1
    done
    for path in /config /downloads; do
        if [ -z "$(ls -A "$path" | head -n 1)" ]; then
            chown "$PUID:$PGID" "$path"
        fi
    done
    chmod 700 /config
    exec su-exec "$PUID:$PGID" /entrypoint.sh
fi
for path in /config /downloads; do
    if [ ! -w "$path" ]; then echo "$path must be writable by $(id -u):$(id -g)" >&2; exit 1; fi
done
exec /app/web115
