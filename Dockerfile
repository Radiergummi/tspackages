# syntax=docker/dockerfile:1
# The builder runs on the build platform and cross-compiles, so a multi-arch
# build doesn't emulate the compiler.
FROM --platform=$BUILDPLATFORM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
# .git is not in the build context, so the revision is passed in.
ARG REVISION
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${REVISION}" \
    -o /out/tspackages ./cmd/tspackages

# Not distroless: git sources need the git and ssh binaries.
FROM debian:stable-slim@sha256:09afc6087a444deec19abd798c3329eb75ced50e45e37455e4fe638ef4bc84db
LABEL org.opencontainers.image.source="https://github.com/Radiergummi/tspackages" \
      org.opencontainers.image.description="A package registry that exists only on your tailnet" \
      org.opencontainers.image.licenses="Apache-2.0"
RUN apt-get update \
    && apt-get install -y --no-install-recommends git openssh-client ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --home-dir /var/lib/tspackages --shell /usr/sbin/nologin tspackages \
    && install -d -o tspackages -g tspackages -m 0700 /var/lib/tspackages
COPY --from=build /out/tspackages /usr/local/bin/tspackages
USER tspackages
VOLUME /var/lib/tspackages
ENTRYPOINT ["/usr/local/bin/tspackages", "-config", "/etc/tspackages/config.yaml"]
