# algo-options engine image. Paper trading only: the binary has no order code.
# Built and pushed by GitHub Actions (.github/workflows/deploy.yml); secrets
# are never in the image. They come from the environment at runtime (see
# docker-compose.yml).

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/algo ./cmd/algo
# Writable dirs for the non-root runtime user (distroless has no shell to mkdir).
RUN mkdir -p /out/data /out/logs

# distroless/static: CA certificates, no shell, no package manager, runs as
# uid 65532. Timezone data is embedded in the binary (time/tzdata).
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/algo /app/algo
COPY --from=build --chown=65532:65532 /out/data /app/data
COPY --from=build --chown=65532:65532 /out/logs /app/logs
COPY config /app/config
ENTRYPOINT ["/app/algo", "-root", "/app"]
CMD ["run"]
