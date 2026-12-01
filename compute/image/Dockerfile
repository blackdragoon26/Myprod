# Build for linux/arm64 and enroll the published manifest by digest.
FROM ubuntu:24.04 AS rootfs
RUN apt-get update && apt-get install -y --no-install-recommends build-essential git python3 ca-certificates && rm -rf /var/lib/apt/lists/* && mkdir /workspace && rm -rf /tmp && ln -s /workspace/tmp /tmp

FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends tini && rm -rf /var/lib/apt/lists/*
COPY --from=rootfs / /runtime/
COPY launch /usr/local/bin/workspace-launch
RUN chmod 0555 /usr/local/bin/workspace-launch
ENTRYPOINT ["/usr/local/bin/workspace-launch"]
COPY transfer.py /runtime/usr/local/lib/workspace-transfer.py
