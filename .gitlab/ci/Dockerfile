# syntax=docker/dockerfile:1
FROM golang:1.27.1-trixie@sha256:8f58fd67ea075142d947a60e0caa4317746a55118d312f027793d382c7741734

ENV GOTOOLCHAIN=local

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        python3 make git curl ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY install-lint.sh /tmp/install-lint.sh
# Optional CA mount supports builds behind a TLS-inspecting proxy without
# embedding that proxy's certificate in the published image.
RUN --mount=type=secret,id=proxy_ca \
    if [ -f /run/secrets/proxy_ca ]; then export CURL_CA_BUNDLE=/run/secrets/proxy_ca; fi; \
    sh /tmp/install-lint.sh && rm /tmp/install-lint.sh
