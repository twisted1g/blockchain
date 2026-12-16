FROM golang:1.27.5-bookworm AS source
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal

FROM source AS build
RUN go build -trimpath -o /out/ ./cmd/...
RUN go test -c -o /out/pos-smoke.test ./internal/posnode

FROM alpine:3.24
RUN apk add --no-cache jq
COPY --from=build /out/ /usr/local/bin/
COPY scripts/init-testnet.sh scripts/check-testnet.sh /usr/local/bin/
COPY scripts/init-pos-testnet.sh /usr/local/bin/
ENTRYPOINT ["bcnode"]
CMD ["--help"]
