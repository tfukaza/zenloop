FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY sdk ./sdk
COPY internal ./internal
COPY examples/toolworker ./examples/toolworker
RUN CGO_ENABLED=0 go build -trimpath -o /agent ./examples/toolworker/cmd/agent && \
    CGO_ENABLED=0 go build -trimpath -o /worker ./examples/toolworker/cmd/worker

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends bash ca-certificates && rm -rf /var/lib/apt/lists/* && \
    mkdir -p /workspace /app && chown -R 65532:65532 /workspace /app
USER 65532:65532

FROM runtime AS agent
COPY --from=builder /agent /usr/local/bin/agent
WORKDIR /app
ENTRYPOINT ["/usr/local/bin/agent"]

FROM runtime AS worker
USER root
RUN printf 'worker-only\n' > /workspace/worker-marker.txt && chown 65532:65532 /workspace/worker-marker.txt
USER 65532:65532
COPY --from=builder /worker /usr/local/bin/worker
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/worker"]
