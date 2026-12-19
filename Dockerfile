FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build

RUN apk add --no-cache git
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=""
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.Version=$VERSION" -o /out/gelato ./cmd/soft

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG VERSION=""
ARG REVISION=""
LABEL org.opencontainers.image.source="https://github.com/wyrd-company/gelato" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"

RUN apk add --no-cache bash git openssh

WORKDIR /gelato
VOLUME /gelato

ENV GELATO_DATA_PATH=/gelato
ENV CI=1

EXPOSE 23231/tcp
EXPOSE 23232/tcp
EXPOSE 23233/tcp
EXPOSE 9418/tcp

COPY --from=build /out/gelato /usr/local/bin/gelato

ENTRYPOINT ["/usr/local/bin/gelato", "serve"]
