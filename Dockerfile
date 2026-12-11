FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY . .

ARG VERSION=dev
ENV CGO_ENABLED=0 GOOS=linux GOAMD64=v1 GOEXPERIMENT="" GOENV=off GOWORK=off GOTOOLCHAIN=local
RUN go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w -buildid= -X main.Version=${VERSION}" -o /out/app ./cmd/app \
	&& mkdir -p /out/data \
	&& touch /out/data/.keep \
	&& chown -R 65532:65532 /out/data

FROM postgres:16.16-alpine3.24@sha256:f2f98726820d0342055351c6e9d36e705f5bfffb3dd53ff556325114b08afb6d AS deployment-db

ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/yaretsuo/gocloudengine" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"

COPY deploy/postgres/lightweight.conf /opt/gce/postgres.conf
COPY deploy/postgres/roles.sh deploy/postgres/roles.sql deploy/oci/installation.sql deploy/oci/ops.sh deploy/oci/wait-db.sh /opt/gce/
COPY --from=builder /out/app /app
# Security fixes newer than the pinned Alpine base. This image always starts
# PostgreSQL as UID 70, so its root-only gosu helper is unnecessary.
RUN apk add --no-cache --upgrade \
      'busybox>=1.37.0-r32' 'busybox-binsh>=1.37.0-r32' 'ssl_client>=1.37.0-r32' \
      'krb5-libs>=1.22.3-r0' 'libcrypto3>=3.5.10-r0' 'libssl3>=3.5.10-r0' \
      'libxml2>=2.13.9-r5' 'libxslt>=1.1.43-r4' 'zlib>=1.4-r0' \
    && rm /usr/local/bin/gosu \
    && mkdir -p /work /data && touch /work/.keep /data/.keep \
    && chown -R 65532:65532 /work /data
ENV STORAGE_ROOT=/data
# PostgreSQL starts as its own UID. One-shot tools explicitly use their own UID.
USER 70:70

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/yaretsuo/gocloudengine" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"

COPY --from=builder --chown=65532:65532 /out/app /app
COPY --from=builder --chown=65532:65532 /out/data /data

ENV APP_ADDR=:8080 \
	STORAGE_ROOT=/data

EXPOSE 8080
USER 65532:65532

# Distroless has no shell/curl; the binary provides a healthcheck subcommand.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
	CMD ["/app", "healthcheck"]

ENTRYPOINT ["/app"]
CMD ["serve"]
