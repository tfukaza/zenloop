# Measurement tools only; this image is not a Zenloop runtime dependency.
FROM python:3.14-bookworm@sha256:a8cf203c684b61fd2676ec5a17159cf68ed38ad471481e1f4ebc4679825250bd
RUN curl --fail --location https://github.com/valkey-io/valkey/archive/refs/tags/9.1.3.tar.gz --output /tmp/valkey.tar.gz \
    && echo '184e34ed2d9b51879b682b5b15205e2b9d677c60280e3cb453be8f520d04e293  /tmp/valkey.tar.gz' | sha256sum --check \
    && tar -xzf /tmp/valkey.tar.gz -C /tmp \
    && make -C /tmp/valkey-9.1.3 -j4 MALLOC=libc BUILD_TLS=no \
    && cp /tmp/valkey-9.1.3/src/valkey-server /usr/local/bin/valkey-server \
    && rm -rf /tmp/valkey-9.1.3 /tmp/valkey.tar.gz
RUN pip install --no-cache-dir psutil==7.2.2
RUN apt-get update \
    && apt-get install -y --no-install-recommends time=1.9-0.2 \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /repo
