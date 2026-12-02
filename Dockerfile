# vgmstream-cli reads the music of the games for the jukebox (NOTICE.md): the official static
# build of its release, checked against its SHA-256. There is none for ARM: there the jukebox
# tells it is not available.
FROM alpine:3@sha256:d56c381f961d307a21b3ca004cf1e3910f106644aefb1f43e654c8a56c4fd395 AS vgmstream
ARG TARGETARCH
ARG VGMSTREAM_VERSION=r2168
ARG VGMSTREAM_LINUX_SHA256=2dfdfddda68e0e36e62f20dc050a4e45f4bc3318c7efeadf8a063df646d57c84
RUN mkdir /out && if [ "$TARGETARCH" = "amd64" ]; then \
      wget -q -O /tmp/vgmstream.zip "https://github.com/vgmstream/vgmstream/releases/download/${VGMSTREAM_VERSION}/vgmstream-linux.zip" && \
      echo "${VGMSTREAM_LINUX_SHA256}  /tmp/vgmstream.zip" | sha256sum -c - && \
      unzip -q /tmp/vgmstream.zip vgmstream-cli -d /out && chmod 755 /out/vgmstream-cli; \
    fi

# pinned by digest: every build uses the same base image; Dependabot updates it
FROM alpine:3@sha256:d56c381f961d307a21b3ca004cf1e3910f106644aefb1f43e654c8a56c4fd395

# opus-tools: opusenc makes the tracks of the jukebox small Opus files
RUN apk add --no-cache tzdata su-exec opus-tools

ENV SLM_DATA_DIR=/usr/local/share/switch-library-manager-web \
    PUID=1000 \
    PGID=1000

RUN mkdir -p $SLM_DATA_DIR /mnt/roms

# set by docker buildx / BuildKit: amd64 or arm64 (make docker-binaries)
ARG TARGETARCH
COPY build/switch-library-manager-web-linux-${TARGETARCH} /usr/local/bin/switch-library-manager-web
COPY docker-entrypoint.sh docker-healthcheck.sh /usr/local/bin/
COPY --from=vgmstream /out/ /usr/local/bin/
# the license and where the source code is (GNU AGPL-3.0)
COPY LICENSE NOTICE.md /usr/share/doc/switch-library-manager-web/
LABEL org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.source="https://github.com/DeLFuS77/switch-library-manager-web"
RUN chmod 755 /usr/local/bin/switch-library-manager-web /usr/local/bin/docker-entrypoint.sh /usr/local/bin/docker-healthcheck.sh

VOLUME $SLM_DATA_DIR
VOLUME /mnt/roms

EXPOSE 3000
# where CyberFoil and Sphaira ask the local network for the library, while installing over the
# network is on (web/netdiscover.go)
EXPOSE 8465/udp

# /healthz answers without authentication, on the "port" of settings.json (docker-healthcheck.sh)
HEALTHCHECK --interval=30s --timeout=5s --start-period=2m --retries=3 \
    CMD ["docker-healthcheck.sh"]

ENTRYPOINT ["docker-entrypoint.sh"]
CMD ["switch-library-manager-web"]
