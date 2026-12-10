FROM golang:1.27-trixie AS text-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go test-tone.opusframes test-chime.opusframes test-chime.wav ./
COPY testdata/ testdata/
RUN CGO_ENABLED=0 go build -trimpath -o /out/sakamoto-go .

FROM text-build AS build
COPY --from=mwader/static-ffmpeg:9.1 /ffmpeg /usr/local/bin/ffmpeg
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends curl pkg-config unzip && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) arch=X64; sha=33157b8cbadcdd3c6cb4df3be18e8bbe7b86e3c65d57d0f1bc9dadc62a768d6a ;; \
      arm64) arch=ARM64; sha=fc119512aefac9cb7652634c16ecb0833a3c4bf91d87b9ec8d6acda03d454349 ;; \
      *) echo "Unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/discord/libdave/releases/download/v1.1.0/cpp/libdave-Linux-${arch}-boringssl.zip" -o /tmp/dave.zip; \
    echo "$sha  /tmp/dave.zip" | sha256sum -c -; \
    unzip -q /tmp/dave.zip -d /opt/dave; \
    mkdir -p /opt/dave/lib/pkgconfig; \
    printf 'Name: dave\nDescription: Discord libdave\nVersion: 1.1.0\nLibs: -L/opt/dave/lib -ldave\nCflags: -I/opt/dave/include/dave\n' >/opt/dave/lib/pkgconfig/dave.pc
ENV PKG_CONFIG_PATH=/opt/dave/lib/pkgconfig
ENV LD_LIBRARY_PATH=/opt/dave/lib
RUN CGO_ENABLED=1 go build -trimpath -tags voicesmoke -o /out/sakamoto-go .

FROM debian:trixie-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
RUN mkdir -p /app/data && chown 65534:65534 /app/data
WORKDIR /app
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/sakamoto-go"]

FROM runtime AS voice
USER root
COPY --from=build /opt/dave/lib/libdave.so /usr/local/lib/
RUN apt-get update && apt-get install -y --no-install-recommends libstdc++6 && rm -rf /var/lib/apt/lists/* && ldconfig
COPY --from=mwader/static-ffmpeg:9.1 /ffmpeg /usr/local/bin/ffmpeg
COPY --from=build /out/sakamoto-go /usr/local/bin/
USER 65534:65534

FROM runtime AS text
COPY --from=text-build /out/sakamoto-go /usr/local/bin/
