# The LiveKit browser client, from the version pinned in package-lock.json.
FROM node:24.24.0-alpine AS web
WORKDIR /web
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
# Licence texts of everything the client bundles, for the notices.
COPY scripts/npm-notices.mjs ./
COPY licenses/npm ./licenses/npm
RUN node npm-notices.mjs licenses/npm > npm-notices.txt

FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go ./
COPY web ./web
COPY --from=web /web/node_modules/livekit-client/dist/livekit-client.umd.js \
     /web/node_modules/livekit-client/dist/livekit-client.e2ee.worker.js ./web/vendor/
# The third-party notices: Go and the compiled-in modules, then the
# browser client's packages. Served at /third-party-notices.txt and kept
# in /licenses in the image.
COPY scripts/go-notices.sh LICENSE ./
COPY --from=web /web/npm-notices.txt ./
RUN { printf 'screenshare is MIT licensed (/licenses/LICENSE). It includes the\nfollowing third-party software, under these licences.\n\n'; \
      sh go-notices.sh; cat npm-notices.txt; } > web/notices/THIRD_PARTY_NOTICES.txt && \
    mkdir -p /out/licenses && cp LICENSE web/notices/THIRD_PARTY_NOTICES.txt /out/licenses/
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/screenshare .

# No shell, no package manager, nothing but the binary.
FROM scratch
LABEL org.opencontainers.image.licenses="MIT"
COPY --from=build /out/licenses /licenses
COPY --from=build /out/screenshare /screenshare
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/screenshare"]
