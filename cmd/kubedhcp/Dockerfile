# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -o /out/kubedhcp ./cmd/kubedhcp
# Kubernetes only puts added capabilities in the bounding set for non-root
# containers, not the effective/ambient set (confirmed live: CapBnd had the
# bits, CapEff/CapAmb didn't) -- NET_BIND_SERVICE/NET_RAW never actually
# take effect for the DHCP socket without this. File capabilities don't
# have that problem: the kernel grants them at exec time regardless of UID.
RUN apt-get update && apt-get install -y --no-install-recommends libcap2-bin \
	&& setcap 'cap_net_admin,cap_net_bind_service,cap_net_raw+eip' /out/kubedhcp

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/kubedhcp /kubedhcp
ENTRYPOINT ["/kubedhcp"]
