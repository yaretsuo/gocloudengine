FROM golang:1.27.4-alpine@sha256:0a5f7fe796599ff487605987432e7619ae45beeb2fba4c2ce0b907879932aebf AS builder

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

FROM postgres:16-alpine@sha256:aa6cb33cf4c19c765cefcf48d96176258800870a9a1e930ad126200f9d825139 AS deployment-db

ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/yaretsuo/gocloudengine" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"

COPY deploy/postgres/lightweight.conf /opt/gce/postgres.conf
COPY deploy/postgres/roles.sh deploy/postgres/roles.sql deploy/oci/installation.sql deploy/oci/ops.sh /opt/gce/
COPY --from=builder /out/app /app
RUN mkdir -p /work /data && touch /work/.keep /data/.keep \
    && chown -R 65532:65532 /work /data
ENV STORAGE_ROOT=/data
# PostgreSQL starts as its own UID. One-shot tools explicitly use their own UID.
USER 70:70

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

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
