# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags="-s -w -X github.com/onionj/lili-agent/internal/release.Version=${VERSION} -X github.com/onionj/lili-agent/internal/release.Commit=${COMMIT}" -o /out/lili-agent ./cmd

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends bash ca-certificates python3 \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 lili \
    && useradd --uid 10001 --gid lili --home-dir /data --no-create-home lili \
    && install -d -m 0700 -o lili -g lili /data
COPY --from=build /out/lili-agent /usr/local/bin/lili-agent
ENV SERVER_ADDRESS=0.0.0.0:8085 LILI_DATA_DIR=/data LILI_ACCESS_MODE=host HOME=/data
WORKDIR /data
USER 0:0
EXPOSE 8085
ENTRYPOINT ["/usr/local/bin/lili-agent"]
CMD ["serve"]
