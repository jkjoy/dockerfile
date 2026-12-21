#!/bin/bash
set -eu

if (( EUID == 0 )); then
    for id in "$PUID" "$PGID"; do
        if [[ ! $id =~ ^[1-9][0-9]{0,9}$ ]] || (( id > 2147483647 )); then
            echo 'PUID 和 PGID 必须是非零的有效用户和组 ID。' >&2
            exit 1
        fi
    done
    groupmod -o -g "$PGID" desktop
    usermod -o -u "$PUID" -g "$PGID" desktop
    if [[ $(stat -c %u:%g /home/desktop) != "$PUID:$PGID" ]]; then
        chown -hR "$PUID:$PGID" /home/desktop
    fi
    chmod 700 /home/desktop
    if [[ -z $(ls -A /downloads) ]]; then
        chown "$PUID:$PGID" /downloads
    fi
    exec setpriv --reuid="$PUID" --regid="$PGID" --clear-groups --no-new-privs dbus-run-session -- "$0"
fi

if [[ ! -w /downloads ]]; then
    echo "下载目录不可写，请为 $PUID:$PGID 授予写权限。" >&2
    exit 1
fi
mkdir -p "$HOME/.config" "$HOME/.local/share" "$HOME/life115"
if [[ ! -e $HOME/Downloads && ! -L $HOME/Downloads ]]; then
    ln -s /downloads "$HOME/Downloads"
fi

if [[ ! ${VNC_PASSWORD:-} =~ ^[!-~]{8}$ ]]; then
    echo '请设置 VNC_PASSWORD，必须是 8 个可见 ASCII 字符。' >&2
    exit 1
fi
XDG_RUNTIME_DIR=$(mktemp -d)
export XDG_RUNTIME_DIR
printf '%s\n' "$VNC_PASSWORD" | tigervncpasswd -f > "$XDG_RUNTIME_DIR/passwd"
unset VNC_PASSWORD
Xtigervnc "$DISPLAY" -geometry 1440x900 -depth 24 -localhost yes \
    -SecurityTypes VncAuth -PasswordFile "$XDG_RUNTIME_DIR/passwd" \
    -rfbport 5901 -nolisten tcp &
for i in {1..100}; do
    if xdpyinfo >/dev/null 2>&1; then break; fi
    sleep 0.1
done
xdpyinfo >/dev/null

openbox &
websockify --web=/usr/share/novnc 6080 127.0.0.1:5901 &
/usr/bin/115life &
wait -n
