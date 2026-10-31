# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ENV CGO_ENABLED=0 GOOS=linux
RUN go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/app ./cmd/app \
	&& mkdir -p /out/data \
	&& touch /out/data/.keep \
	&& chown -R 65532:65532 /out/data

FROM gcr.io/distroless/static-debian12:nonroot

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
