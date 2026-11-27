ARG NODE_IMAGE
ARG TASK_IMAGE
FROM ${NODE_IMAGE} AS runtimes
WORKDIR /opt/pilot
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund \
    && node node_modules/@anthropic-ai/claude-code/install.cjs

FROM ${TASK_IMAGE}
ARG BASE_COMMIT
USER root
COPY --from=runtimes /usr/local/bin/node /usr/local/bin/node
COPY --from=runtimes /opt/pilot /opt/pilot
COPY zlc /opt/pilot/bin/zlc
COPY resource-collector /opt/pilot/bin/resource-collector
RUN apt-get update && apt-get install -y --no-install-recommends ripgrep ca-certificates \
    && rm -rf /var/lib/apt/lists/*
RUN ln -s /opt/pilot/node_modules/.bin/pi /opt/pilot/bin/pi \
    && ln -s /opt/pilot/node_modules/.bin/claude /opt/pilot/bin/claude \
    && git -C /testbed reset --hard "$BASE_COMMIT" \
    && BASE_TREE=$(git -C /testbed rev-parse "$BASE_COMMIT^{tree}") \
    && git -C /testbed ls-files -z > /tmp/pilot-files \
    && git -C /testbed archive --format=tar "$BASE_COMMIT" > /tmp/pilot-base.tar \
    && tar -xf /tmp/pilot-base.tar -C /testbed && rm /tmp/pilot-base.tar \
    && rm -rf /testbed/.git \
    && git -C /testbed init \
    && git -C /testbed add --force --pathspec-from-file=/tmp/pilot-files --pathspec-file-nul \
    && git -C /testbed -c user.name=Pilot -c user.email=pilot@localhost commit -qm pilot-base \
    && test "$(git -C /testbed rev-parse HEAD^{tree})" = "$BASE_TREE" \
    && rm /tmp/pilot-files \
    && mkdir -p /testbed/.zenloop /home/pilot /artifacts \
    && chmod -R a+rwX /testbed /home/pilot /artifacts
ENV PATH=/opt/pilot/bin:/opt/miniconda3/envs/testbed/bin:/usr/local/bin:/usr/bin:/bin
ENV HOME=/home/pilot PYTHONDONTWRITEBYTECODE=1 PYTHONNOUSERSITE=1
WORKDIR /testbed
USER 1000:1000
ENTRYPOINT []
CMD ["tail", "-f", "/dev/null"]
