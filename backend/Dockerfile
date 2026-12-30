# Copyright The Linux Foundation and each contributor to LFX.
# SPDX-License-Identifier: MIT

FROM --platform=$BUILDPLATFORM cgr.dev/chainguard/go:latest-dev@sha256:12b02b9f84197e22786e72eb18a584c3f5f4603710cec5b7b951e351504e1d4f AS builder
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
