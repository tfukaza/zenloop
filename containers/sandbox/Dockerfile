FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY sdk ./sdk
RUN CGO_ENABLED=0 go build -o /zenloop-sandbox ./sdk/tool/sandbox/internal/runnercmd

FROM python:3.14-slim-bookworm
COPY --from=builder /zenloop-sandbox /usr/local/bin/zenloop-sandbox
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/zenloop-sandbox"]
