# Copyright The Linux Foundation and each contributor to LFX.
# SPDX-License-Identifier: MIT

FROM --platform=$BUILDPLATFORM cgr.dev/chainguard/go:latest-dev@sha256:a9d161c76f4c8e71ecc9bb3c8d8c9406ce3c834d1d4bd0f4f4037bfc2cfecf55 AS builder
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY db/migrations/ db/migrations/
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /build/bin/ ./cmd/import ./cmd/migrate ./cmd/verify

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
WORKDIR /app
COPY --from=builder /build/bin/ ./
USER 65532:65532
ENTRYPOINT ["/app/import"]
