ARG BUILD_VERSION=3.0.0.12

FROM alpine:3.25 AS source
ARG BUILD_VERSION
ADD https://codeload.github.com/Xerolux/modbridge/tar.gz/refs/tags/v${BUILD_VERSION} /tmp/modbridge.tar.gz
RUN mkdir /source && tar -xzf /tmp/modbridge.tar.gz -C /source --strip-components=1

FROM node:26-alpine AS frontend
WORKDIR /frontend
COPY --from=source /source/frontend/package*.json ./
RUN npm ci
COPY --from=source /source/frontend/ ./
RUN npm run build

FROM golang:1.27.5-alpine AS builder
ARG BUILD_VERSION
RUN apk add --no-cache gcc musl-dev
WORKDIR /source
COPY --from=source /source/go.mod /source/go.sum ./
RUN go mod download && go mod verify
COPY --from=source /source/ ./
RUN rm -rf pkg/web/dist
COPY --from=frontend /frontend/dist/ ./pkg/web/dist/
RUN VERSION="${BUILD_VERSION:-$(cat version.txt 2>/dev/null || echo dev)}" && \
    CGO_ENABLED=1 go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /modbridge .

FROM alpine:3.25
RUN apk add --no-cache ca-certificates tzdata su-exec && adduser -D -u 1000 appuser
WORKDIR /app
COPY --from=builder /modbridge /app/modbridge
COPY run.sh /usr/local/bin/run-modbridge-ha
RUN chmod 0555 /usr/local/bin/run-modbridge-ha
ENV WEB_PORT=:8080 \
    MODBRIDGE_HA_INGRESS=1 \
    MODBRIDGE_DATA_DIR=/data/modbridge \
    MODBRIDGE_LOG_DIR=/data/modbridge/logs \
    MODBRIDGE_CONFIG=/data/modbridge/config.json
CMD ["/bin/sh", "/usr/local/bin/run-modbridge-ha"]
