# syntax=docker/dockerfile:1
FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50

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
