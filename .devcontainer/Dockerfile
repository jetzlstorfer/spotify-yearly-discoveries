FROM docker.io/library/node:24-bookworm-slim AS node
FROM docker.io/golangci/golangci-lint:v2.16.0 AS lint
FROM mcr.microsoft.com/devcontainers/go:1.27-bookworm

COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/npm
COPY --from=lint /usr/bin/golangci-lint /go/bin/golangci-lint

ARG NPM_REGISTRY=https://registry.npmjs.org/
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && npm install --global --registry="$NPM_REGISTRY" --no-audit --no-fund azurite@3.38.0 \
    && npm cache clean --force

ARG FUNC_VERSION=4.17.0
RUN set -eu; case "$(dpkg --print-architecture)" in \
      amd64) arch=x64; digest=39a83314502804bcfb70b5a9f280ae9a1afe7fe6a6c33386a05087a2c424ecd3 ;; \
      arm64) arch=arm64; digest=5cac628fc65beabf8bce9119183bccb0aa5808294f596a9b7cbc839e2e68bfe6 ;; \
      *) echo "Unsupported Functions architecture" >&2; exit 1 ;; \
    esac; \
    curl -fsSL --retry 3 "https://github.com/Azure/azure-functions-core-tools/releases/download/${FUNC_VERSION}/Azure.Functions.Cli.linux-${arch}.${FUNC_VERSION}.zip" -o /tmp/func.zip; \
    echo "$digest  /tmp/func.zip" | sha256sum -c -; \
    unzip -q /tmp/func.zip -d /opt/azure-functions; \
    chmod +x /opt/azure-functions/func; \
    ln -s /opt/azure-functions/func /usr/local/bin/func; \
    rm /tmp/func.zip
