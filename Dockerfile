# syntax=docker/dockerfile:1

FROM alpine:3.22 AS prep
RUN addgroup -S -g 10000 vault-agent && \
    adduser  -S -u 10000 -G vault-agent -s /sbin/nologin vault-agent && \
    mkdir -p /app/policy && \
    chown -R vault-agent:vault-agent /app

FROM --platform=$BUILDPLATFORM cgr.dev/chainguard/go:latest-dev@sha256:fe9cf0af05cab0bc2b640f9f636713c7aabd64542e970a21db785fb1df31af98 AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# 使用 BuildKit 依每個 target platform 注入的值，避免不同架構共用錯誤的 binary。
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
      -trimpath \
      -ldflags="-s -w" \
      -o /vault-agent ./cmd/vault-agent/

FROM cgr.dev/chainguard/static:latest@sha256:2fdfacc8d61164aa9e20909dceec7cc28b9feb66580e8e1a65b9f2443c53b61b

COPY --from=prep /etc/passwd /etc/passwd
COPY --from=prep /etc/group  /etc/group
COPY --from=prep --chown=10000:10000 /app /app


ENV TZ=Asia/Taipei

COPY --from=builder /vault-agent /vault-agent

WORKDIR /app

USER vault-agent:vault-agent

ENTRYPOINT ["/vault-agent"]
