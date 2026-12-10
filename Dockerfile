FROM golang:1.27.5-bookworm AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -o /out/ ./cmd/...

FROM alpine:3.24
RUN apk add --no-cache jq
COPY --from=build /out/ /usr/local/bin/
COPY scripts/init-testnet.sh /usr/local/bin/init-testnet
ENTRYPOINT ["bcnode"]
CMD ["--help"]
