FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY sdk ./sdk
COPY code ./code
COPY internal/httpbody ./internal/httpbody
RUN CGO_ENABLED=0 go build -trimpath -tags zenloop_anthropic -o /zlc ./code/cli

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=builder /zlc /usr/local/bin/zlc
RUN mkdir -p /workspace /artifacts && chown 65532:65532 /workspace /artifacts
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/zlc"]
