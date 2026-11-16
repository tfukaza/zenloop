FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY sdk ./sdk
COPY code ./code
COPY internal ./internal
COPY examples/deployment/team ./examples/deployment/team
RUN CGO_ENABLED=0 go build -trimpath -tags zenloop_anthropic -o /team ./examples/deployment/team
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=builder /team /usr/local/bin/team
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/team"]
