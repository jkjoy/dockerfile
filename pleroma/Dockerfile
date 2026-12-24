ARG PLEROMA_VER=v2.12.0
FROM git.pleroma.social/pleroma/pleroma:${PLEROMA_VER} AS release

FROM alpine:3.23
ARG UID=911
ARG GID=911
ENV HOME=/pleroma VIPS_BLOCK_UNTRUSTED=1

RUN apk add --no-cache vips vips-heif \
    exiftool imagemagick libmagic ncurses postgresql-client ffmpeg \
    ca-certificates

RUN addgroup -g ${GID} pleroma \
    && adduser -h /pleroma -s /bin/false -D -G pleroma -u ${UID} pleroma

ARG DATA=/var/lib/pleroma
RUN mkdir -p /etc/pleroma \
    && chown -R pleroma /etc/pleroma \
    && mkdir -p ${DATA}/uploads \
    && mkdir -p ${DATA}/static \
    && chown -R pleroma ${DATA}

COPY ./pleroma/config.exs /etc/pleroma/config.exs

RUN chown -R pleroma /etc/pleroma
RUN chmod o= /etc/pleroma/config.exs
RUN chmod g-w /etc/pleroma/config.exs


USER pleroma
WORKDIR /pleroma

COPY --from=release --chown=pleroma:pleroma /opt/pleroma/ /pleroma/

RUN wget https://gitlab.com/soapbox-pub/soapbox/-/jobs/artifacts/v3.2.0/download?job=build-production -O soapbox-fe.zip
RUN mkdir -p ${DATA}/static/frontends
RUN busybox unzip -q -d ${DATA}/static/frontends/soapbox soapbox-fe.zip
RUN rm soapbox-fe.zip

ARG SMOJI_REF=169ba0abd450479152921d4d32450ed07387ef30
RUN wget https://codeload.github.com/DejavuMoe/Smoji/zip/${SMOJI_REF} -O smoji.zip
RUN busybox unzip -q -d ${DATA}/static smoji.zip
RUN mv ${DATA}/static/Smoji-${SMOJI_REF} ${DATA}/static/emoji
RUN rm ${DATA}/static/emoji/.gitignore ${DATA}/static/emoji/LICENSE ${DATA}/static/emoji/README.md
RUN rm smoji.zip

COPY ./pleroma/static/* ${DATA}/static/frontends/soapbox/static/

RUN test -x ./docker-entrypoint.sh && test -x ./bin/pleroma_ctl \
    && test -s ${DATA}/static/frontends/soapbox/static/index.html \
    && ./bin/pleroma version

EXPOSE 4000

ENTRYPOINT ["/pleroma/docker-entrypoint.sh"]
