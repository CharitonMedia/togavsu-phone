# Phone and meetings module image.
#
# Build stage: Ubuntu 26.04 with the official Go tarball, checksum pinned.
# Final stage: scratch, holding the CA certificates, the time zone database, an
# empty /tmp, the notices for those two data sets and the module binary.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS build
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends ca-certificates curl tzdata \
 && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
      amd64) sum="$GO_SHA256_AMD64" ;; \
      arm64) sum="$GO_SHA256_ARM64" ;; \
      *) echo "unsupported architecture: $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz"; \
    echo "${sum}  /tmp/go.tar.gz" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tar.gz; \
    rm /tmp/go.tar.gz
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/phone ./cmd/phone
# The final image's whole file tree, so one COPY keeps every mode as set here.
RUN set -eu; \
    mkdir -p /rootfs/etc/ssl/certs /rootfs/usr/share/doc/ca-certificates /rootfs/usr/share/doc/tzdata; \
    cp /etc/ssl/certs/ca-certificates.crt /rootfs/etc/ssl/certs/ca-certificates.crt; \
    cp -a /usr/share/zoneinfo /rootfs/usr/share/zoneinfo; \
    cp /usr/share/doc/ca-certificates/copyright /rootfs/usr/share/doc/ca-certificates/copyright; \
    cp /usr/share/doc/tzdata/copyright /rootfs/usr/share/doc/tzdata/copyright; \
    mkdir /rootfs/tmp; chmod 1777 /rootfs/tmp; \
    install -m 0755 /out/phone /rootfs/phone

FROM scratch
COPY --from=build /rootfs/ /
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/phone", "serve"]
