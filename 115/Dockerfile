# syntax=docker/dockerfile:1
FROM debian:bookworm-slim

RUN --mount=type=bind,source=115Life_37.3.3.deb,target=/tmp/115life.deb \
    apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        /tmp/115life.deb ca-certificates fonts-noto-cjk dbus-x11 \
        tigervnc-standalone-server tigervnc-tools x11-utils openbox novnc websockify \
        libgl1-mesa-dri libgl1 libice6 libsm6 && \
    test -x /usr/bin/115life && test -f /usr/share/novnc/vnc.html && \
    rm -rf /var/lib/apt/lists/*

RUN useradd -m -u 1000 desktop && \
    install -d -m 1777 /tmp/.X11-unix && \
    printf '%s\n' '<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=vnc.html?autoconnect=true&amp;resize=scale"><a href="vnc.html?autoconnect=true&amp;resize=scale">打开 115</a>' > /usr/share/novnc/index.html && \
    install -d -o desktop -g desktop /downloads /home/desktop/.config /home/desktop/.local/share /home/desktop/life115 && \
    ln -s /home/desktop/life115 /opt/115life/life115 && \
    ln -s /downloads /home/desktop/Downloads

COPY --chmod=755 start.sh /usr/local/bin/start-115
RUN sed -i 's/\r$//' /usr/local/bin/start-115
ENV DISPLAY=:1 LANG=C.UTF-8 LIBGL_ALWAYS_SOFTWARE=1
USER desktop
WORKDIR /home/desktop
EXPOSE 6080
CMD ["dbus-run-session", "--", "/usr/local/bin/start-115"]
