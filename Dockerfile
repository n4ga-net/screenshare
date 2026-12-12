# The LiveKit browser client, from the version pinned in package-lock.json.
FROM node:24.24.0-alpine AS web
WORKDIR /web
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund

FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go ./
COPY web ./web
COPY --from=web /web/node_modules/livekit-client/dist/livekit-client.umd.js ./web/vendor/
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/screenshare .

# No shell, no package manager, nothing but the binary.
FROM scratch
COPY --from=build /out/screenshare /screenshare
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/screenshare"]
