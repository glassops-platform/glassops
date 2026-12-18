# The glassops image: the CLI plus a pinned Salesforce CLI, sfdx-git-delta and the Salesforce
# community plugin.

FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY schemas ./schemas
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/glassops ./cmd/glassops

FROM alpine:3.25
# Alpine 3.25 ships Node 26, the active LTS. The pinned Salesforce CLI needs Node 22.20 or newer.
RUN apk add --no-cache nodejs npm git coreutils ca-certificates \
    && git config --system --add safe.directory '*'
# safe.directory: CI systems mount the checkout owned by a different user than the
# container's, and git refuses to read such a repository without it.

# Keep sf's plugins and data outside $HOME. CI systems often replace $HOME inside a
# container step, which would hide plugins installed under the build user's home.
ENV SF_DATA_DIR=/usr/local/share/sf \
    SF_CACHE_DIR=/usr/local/share/sf-cache \
    SF_AUTOUPDATE_DISABLE=true \
    SF_DISABLE_TELEMETRY=true

ARG SF_CLI_VERSION=2.162.7
# The registry's integrity value for that sf version. Bump both together, reading the new value
# with: npm view @salesforce/cli@<version> dist.integrity
ARG SF_CLI_INTEGRITY=sha512-Z6G2jPziJ2EE8eU6j0sdBRcJGxxHSeIZFLZYsh3vfes7oK0q9HItmnrAdaiKHggAFlYZen+LftpIv8uvJE5ljA==
ARG SGD_VERSION=6.45.1
# The Salesforce CLI installs some plugins from npm on first use. plugin-community
# (sf community publish) is one. It is installed here at the version this CLI names, so an
# exec step never downloads code while it holds a login, and the image digest covers it.
ARG SF_COMMUNITY_VERSION=4.0.31
# sf is installed with npm 11, because npm 12 ignores the npm-shrinkwrap.json that pins every
# dependency of some sf releases and resolves them afresh. Other releases, 2.162.7 among them,
# carry their dependency tree inside the package instead. Either way the package is downloaded
# first, checked against SF_CLI_INTEGRITY and installed from that file. check-sf-lockfile.js
# then fails the build if the installed tree differs from the release, from its
# npm-shrinkwrap.json when it has one and from the tree inside the package otherwise, so the
# image holds sf exactly as Salesforce released it.
ARG SF_INSTALL_NPM_VERSION=11.12.1
RUN --mount=type=bind,source=scripts/docker/check-sf-lockfile.js,target=/tmp/check-sf-lockfile.js \
    --mount=type=bind,source=docker/sf-plugins/glassops,target=/tmp/sf-plugins \
    npx --yes npm@${SF_INSTALL_NPM_VERSION} pack --silent --pack-destination /tmp @salesforce/cli@${SF_CLI_VERSION} \
    && node /tmp/check-sf-lockfile.js --integrity /tmp/salesforce-cli-${SF_CLI_VERSION}.tgz "${SF_CLI_INTEGRITY}" \
    && mkdir /tmp/sf-release && tar -xzf /tmp/salesforce-cli-${SF_CLI_VERSION}.tgz -C /tmp/sf-release \
    && npx --yes npm@${SF_INSTALL_NPM_VERSION} install -g --prefix /usr/local /tmp/salesforce-cli-${SF_CLI_VERSION}.tgz \
    && if [ -f /tmp/sf-release/package/npm-shrinkwrap.json ]; \
       then node /tmp/check-sf-lockfile.js /usr/local/lib/node_modules/@salesforce/cli; \
       else node /tmp/check-sf-lockfile.js /usr/local/lib/node_modules/@salesforce/cli --bundled /tmp/sf-release/package; fi \
    && rm -rf /tmp/sf-release /tmp/salesforce-cli-${SF_CLI_VERSION}.tgz \
    && mkdir -p "$SF_DATA_DIR" \
    && cp /tmp/sf-plugins/package.json /tmp/sf-plugins/package-lock.json "$SF_DATA_DIR"/ \
    && echo y | sf plugins install sfdx-git-delta@${SGD_VERSION} \
    && sf plugins install @salesforce/plugin-community@${SF_COMMUNITY_VERSION} \
    && sf community publish --help > /dev/null \
    && sf plugins --json > /dev/null \
    && node /tmp/check-sf-lockfile.js "$SF_DATA_DIR" /tmp/sf-plugins/package-lock.json \
    && npm cache clean --force \
    && rm -rf /root/.npm

# The plugins resolve their own dependencies when sf installs them, so a rebuild could drift.
# docker/sf-plugins/glassops/ holds the package.json and package-lock.json that install produced.
# They are copied into SF_DATA_DIR first, where npm honors the lockfile, and check-sf-lockfile.js
# fails the build if any installed package differs from the committed lockfile. That also
# fails a build whose plugin version no longer matches the lockfile. To refresh the lockfile
# after a plugin version bump, bump its ARG, then build once with the cp and check lines
# above removed, copy package.json and package-lock.json out of /usr/local/share/sf in that
# image into docker/sf-plugins/glassops/, restore the lines and build again.

# cosign signs and verifies PERMITs keyless (policy.permit.signing: sigstore), and opa runs
# opt-in Rego rules (policy.rego). Both are separate Apache-2.0 programs, copied from their
# official images pinned by digest.
COPY --from=gcr.io/projectsigstore/cosign:v2.5.3@sha256:f1946d0f30fc8e3777b02f2201e02efdba9fe38f4918162f937052fac98e083f /ko-app/cosign /usr/local/bin/cosign
COPY --from=openpolicyagent/opa:1.22.0-static@sha256:906bfc9904b2693733e7959d71773dd073e6c135cf06f26d955abe94603e82b3 /opa /usr/local/bin/opa
COPY --from=build /out/glassops /usr/local/bin/glassops
COPY LICENSE THIRD_PARTY_NOTICES /usr/share/doc/glassops/
ENTRYPOINT ["glassops"]
