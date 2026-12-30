FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY sdk ./sdk
RUN GOWORK=off CGO_ENABLED=0 go -C sdk build -o /zenloop-sandbox ./tool/sandbox/cmd/zenloop-sandbox

FROM python:3.14-slim-bookworm
COPY --from=builder /zenloop-sandbox /usr/local/bin/zenloop-sandbox
USER 65532:65532
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/zenloop-sandbox"]
