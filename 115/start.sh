#!/bin/bash
set -eu

if [[ ! -w /downloads ]]; then
    echo '下载目录不可写，请给 UID 1000 授予宿主机下载目录的写权限。' >&2
    exit 1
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
