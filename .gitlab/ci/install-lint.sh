#!/bin/sh
set -eu

curl --fail --location --silent --show-error --retry 4 --retry-delay 2 --retry-max-time 180 --connect-timeout 15 --max-time 60 https://github.com/golangci/golangci-lint/releases/download/v2.14.0/golangci-lint-2.14.0-linux-amd64.tar.gz -o /tmp/golangci-lint.tar.gz
echo 'ab90aeb7b066f92a33415b638a50fe5344bbb75a0d32ad30cc248d88f81032ab  /tmp/golangci-lint.tar.gz' | sha256sum --check
tar -xzf /tmp/golangci-lint.tar.gz -C /tmp
install -m 0755 /tmp/golangci-lint-2.14.0-linux-amd64/golangci-lint /usr/local/bin/golangci-lint
rm -rf /tmp/golangci-lint.tar.gz /tmp/golangci-lint-2.14.0-linux-amd64
golangci-lint version
