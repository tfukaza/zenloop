FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum go.work ./
COPY code ./code
COPY sdk ./sdk
RUN CGO_ENABLED=0 go build -trimpath -o /worker ./code/toolcontainer/cmd/worker && \
    CGO_ENABLED=0 go build -trimpath -o /runner ./sdk/tool/sandbox/cmd/zenloop-sandbox

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends bash git python3 && rm -rf /var/lib/apt/lists/* && mkdir /workspace
COPY --from=builder /worker /usr/local/bin/zlc-tool-worker
COPY --from=builder /runner /usr/local/bin/zlc-tool-runner
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/zlc-tool-worker"]

FROM builder AS qualification-build
RUN CGO_ENABLED=0 go build -trimpath -o /test-worker ./code/toolcontainer/internal/testworker

FROM runtime AS qualification
COPY --from=qualification-build /test-worker /usr/local/bin/zlc-tool-worker

FROM runtime AS reference
