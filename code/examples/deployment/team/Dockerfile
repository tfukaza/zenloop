FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum go.work ./
COPY sdk ./sdk
COPY code ./code
COPY internal/brokerwire ./internal/brokerwire
RUN CGO_ENABLED=0 go build -trimpath -tags zenloop_anthropic -o /team ./code/examples/deployment/team
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=builder /team /usr/local/bin/team
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/team"]
