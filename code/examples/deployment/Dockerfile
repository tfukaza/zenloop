FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum go.work ./
COPY sdk ./sdk
COPY code ./code
RUN CGO_ENABLED=0 go build -trimpath -tags zenloop_anthropic -o /workload ./code/examples/deployment/workload

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=builder /workload /usr/local/bin/workload
RUN mkdir -p /workspace /artifacts && chown 65532:65532 /workspace /artifacts
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/workload"]
