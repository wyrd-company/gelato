FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build

RUN apk add --no-cache git
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=""
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.Version=$VERSION" -o /out/gelato ./cmd/soft

FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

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
