# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -o /out/kubedhcp ./cmd/kubedhcp

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/kubedhcp /kubedhcp
ENTRYPOINT ["/kubedhcp"]
