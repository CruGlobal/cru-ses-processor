# GO_VERSION set by build.sh from .tool-versions
ARG GO_VERSION=1.27.5
# The builder runs on the build machine's own platform and cross-compiles for
# the image's platform (build.sh asks for linux/amd64), so it is fast on an
# arm64 Mac too.
FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/golang:${GO_VERSION}-trixie AS build

WORKDIR /src

# A static binary, so it runs on Lambda's OS-only runtime with nothing else.
ENV CGO_ENABLED=0

# Download modules first so this layer caches between code changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Lambda's OS-only runtime runs a binary named bootstrap. The lambda.norpc tag
# leaves out the RPC mode only the retired go1.x runtime used.
ARG TARGETOS
ARG TARGETARCH
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -tags lambda.norpc -trimpath -ldflags="-s -w" -o /out/bootstrap ./cmd/handler

# Download and extract the secrets-lambda-extension. This stage only downloads
# files, so it runs on the build machine's own platform. The tarball is the
# linux-amd64 build, which matches the image build.sh asks for.
#
# PINNED, both the alpine base and the release. Pipeline v2 builds one image and
# promotes those exact bytes to production, so every build input is a fixed
# version: two builds of the same commit must not ship different runtimes.
FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/alpine:3.25.0 AS extension
ARG SECRETS_EXTENSION_VERSION=v1.2.0
RUN mkdir -p /opt/secrets-lambda-extension && \
    wget https://github.com/CruGlobal/secrets-lambda-extension/releases/download/${SECRETS_EXTENSION_VERSION}/secrets-lambda-extension-linux-amd64.tar.gz -q -O - |tar -xzC /opt/secrets-lambda-extension/

# Datadog Lambda extension, pinned. A named stage rather than an inline
# `COPY --from=public.ecr.aws/datadog/lambda-extension:latest` so the version is
# a literal tag on a FROM line: reproducible, and visible to Dependabot's docker
# ecosystem, which only ever parses FROM.
FROM public.ecr.aws/datadog/lambda-extension:106 AS datadog-extension

# Lambda's OS-only base image, the one for Go and other compiled languages.
FROM public.ecr.aws/lambda/provided:al2023

# The Lambda base image trails Amazon Linux security fixes, and its package repo
# is locked to the release it was built from, so a plain `dnf upgrade` finds
# nothing. Upgrade the OS packages to at least this Amazon Linux 2023 release.
# It is a floor, not a pin: the base tag floats, and once AWS ships a newer base
# this step changes nothing. The base image's dnf.conf skips an unreachable repo
# and exits 0, so the setopt makes a CDN outage or a bad release fail the build
# instead of shipping the old packages. To bump it, build once with
# DOCKER_ARGS="--build-arg AL2023_RELEASE=latest" ./build.sh and read
# `rpm -q --qf '%{VERSION}\n' system-release` inside that image.
ARG AL2023_RELEASE=2023.12.20261215
RUN dnf --releasever=${AL2023_RELEASE} --setopt=amazonlinux.skip_if_unavailable=0 \
      upgrade -y && dnf clean all

# NOTE: pipeline v2 is build-once. ONE env-agnostic image is promoted from
# release-candidate to production, so nothing environment-specific may be baked
# in. The aws/lambda/app Terraform module supplies PROJECT_NAME, ENVIRONMENT
# and the DD_* settings as function environment variables at deploy time.

# Copy the secrets-lambda-extension from the extension stage
COPY --from=extension /opt/secrets-lambda-extension /opt/secrets-lambda-extension

# Setup DataDog metrics/logs: copy the lambda-extension. The Datadog wrapper in
# cmd/handler/main.go sends it enhanced metrics and traces, internal/metrics
# sends it the cru.sesv2.* metrics, and it forwards the logs.
COPY --from=datadog-extension /opt/. /opt/

# The function itself. The base image's runtime looks for it here.
COPY --from=build /out/bootstrap ${LAMBDA_TASK_ROOT}/bootstrap

# Secrets. The OS-only runtime ignores AWS_LAMBDA_EXEC_WRAPPER, the way the
# Node.js image started the secrets wrapper, so this image starts it itself.
# The wrapper reads the app's SSM parameters into the environment, then runs
# the base image's own entry point, which runs bootstrap. If the wrapper can't
# read them, it exits and the function fails to start. Keep this line: without
# it the function starts with no SNS topic ARN and no error reporting token.
ENTRYPOINT ["/opt/secrets-lambda-extension/secrets-wrapper", "/lambda-entrypoint.sh"]
# The base image's entry point needs a handler name and only passes it on as
# _HANDLER, which bootstrap ignores. The Terraform module sets its own value,
# and that is fine.
CMD ["bootstrap"]

# The commit this image is built from, passed by build-candidate as
# --build-arg GIT_SHA. Error reports send it as their code_version, so each
# error lines up with the release that shipped it. Empty for local builds, and
# placed near the end for the same reason as VERSION below.
ARG GIT_SHA=""
ENV GIT_SHA=${GIT_SHA}

# Build identity -> Datadog version (D10 bare suffix, e.g. 2026-07-24-10058).
# Passed by build-candidate as --build-arg VERSION (build.sh forwards
# $DOCKER_ARGS); "dev" for local builds. Runtime-only and last on purpose: a
# new build number then invalidates no earlier layer.
ARG VERSION="dev"
ENV DD_VERSION=${VERSION}
