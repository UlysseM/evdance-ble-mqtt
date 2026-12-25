FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/evdance-ble-mqtt ./app

FROM scratch

COPY --from=builder /out/evdance-ble-mqtt /usr/local/bin/evdance-ble-mqtt

ENTRYPOINT ["/usr/local/bin/evdance-ble-mqtt"]
