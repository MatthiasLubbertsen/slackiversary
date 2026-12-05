# syntax=docker/dockerfile:1
# Build on the native platform and cross-compile, so arm64 images don't need emulation.
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/slackiversary .

FROM alpine:3.20
# ca-certificates: the Slack API is HTTPS. tzdata: not needed by the app, but handy for logs.
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app && mkdir /data && chown app /data
COPY --from=build /out/slackiversary /usr/local/bin/slackiversary
USER app
ENV ADDR=:8080 DATA_DIR=/data
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["slackiversary"]
