FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum go.work ./
COPY sdk ./sdk
COPY code ./code
COPY internal/brokerwire ./internal/brokerwire
RUN go -C code/broker build -trimpath -o /zlc-broker ./cli
RUN curl --fail --location https://github.com/valkey-io/valkey/archive/refs/tags/9.1.3.tar.gz --output /tmp/valkey.tar.gz \
 && echo '184e34ed2d9b51879b682b5b15205e2b9d677c60280e3cb453be8f520d04e293  /tmp/valkey.tar.gz' | sha256sum --check \
 && tar -xzf /tmp/valkey.tar.gz -C /tmp \
 && make -C /tmp/valkey-9.1.3 -j4 MALLOC=libc BUILD_TLS=no
FROM debian:bookworm-slim
COPY --from=builder /zlc-broker /usr/local/bin/zlc-broker
COPY --from=builder /tmp/valkey-9.1.3/src/valkey-server /usr/local/bin/valkey-server
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/zlc-broker"]
