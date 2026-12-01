FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

ARG TARGETARCH
ARG VERSION=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY pkg/ pkg/

RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH \
    go build -ldflags "-X main.version=$VERSION" -o /caa-csi-block-driver ./cmd/

FROM alpine:3.19
RUN apk add --no-cache e2fsprogs e2fsprogs-extra blkid
COPY --from=builder /caa-csi-block-driver /caa-csi-block-driver
# The driver only serves gRPC on a unix socket (default endpoint); check it exists.
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD test -S /csi/csi.sock || exit 1
ENTRYPOINT ["/caa-csi-block-driver"]
