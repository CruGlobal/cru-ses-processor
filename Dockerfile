# GO_VERSION set by build.sh from .tool-versions
ARG GO_VERSION=1.27.5
# The builder runs on the build machine's own platform and cross-compiles for
# the image's platform (build.sh asks for linux/amd64), so it is fast on an
# arm64 Mac too.
FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/golang:${GO_VERSION}-trixie AS build

WORKDIR /src

# Static binaries. The final image has no C library, no shell and nothing else
# to link against, so every binary in it must stand alone.
ENV CGO_ENABLED=0
ARG TARGETOS
ARG TARGETARCH

# Download modules first so this layer caches between code changes.
COPY go.mod go.sum ./
RUN go mod download

# The secrets-lambda-extension, built from source at the version go.mod pins
# (it is a `tool` there, so Dependabot's Go updates move it). Built here, it
# links against this app's Go and AWS SDK, not the ones the release tarball was
# built with. It needs only go.mod, so it caches with the modules.
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/secrets github.com/CruGlobal/secrets-lambda-extension

COPY . .
# The function, named bootstrap as Lambda's own base images name it. The
# lambda.norpc tag leaves out the RPC mode only the retired go1.x runtime used.
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -tags lambda.norpc -trimpath -ldflags="-s -w" -o /out/bootstrap ./cmd/handler

# The two files Lambda mounts its own copies over when it starts the function
# (AWS "Required paths" for container images). Lambda can only mount over a
# file that is already in the image, and distroless has neither. hosts is the
# one that bit us: with no hosts file, `localhost` goes to DNS, and in our VPC
# that lookup returns an address that never answers. The Datadog wrapper calls
# http://localhost:8124 at start, so it hung until the 10s init timeout, on
# every cold start. resolv.conf may be empty; Lambda supplies the DNS settings.
RUN mkdir -p /out/etc && : > /out/etc/resolv.conf && \
    printf '127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n' > /out/etc/hosts && \
    chmod 0644 /out/etc/resolv.conf /out/etc/hosts

# Datadog's Lambda extension, the static build. The plain tag is linked to
# glibc and cannot start on the base below, and an extension that cannot start
# fails the function's init. So keep the -alpine suffix when this moves.
# Pinned by version and digest; Dependabot's docker updates bump both.
FROM public.ecr.aws/datadog/lambda-extension:107-alpine@sha256:7e99fbe9e32beb5a858633a4e0b245e33a730f5ec3009ce699a46974064d5e54 AS datadog

# A base with no shell, no package manager and no C library: certificates,
# tzdata and a passwd file, and that is all. Fewer packages for Inspector to
# flag, and nothing for an attacker to run. Pinned by digest, which Dependabot
# bumps, because under build-once a new base only arrives with a commit.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

# NOTE: pipeline v2 is build-once. ONE env-agnostic image is promoted from
# release-candidate to production, so nothing environment-specific may be baked
# in. The aws/lambda/app Terraform module supplies PROJECT_NAME, ENVIRONMENT
# and the DD_* settings as function environment variables at deploy time.

# Only the secrets binary. Its bash wrapper (secrets-wrapper) has no shell to
# run in here; `secrets exec` below does the same job without one.
COPY --from=build /out/secrets /opt/secrets-lambda-extension/bin/secrets

# DNS settings and localhost for Lambda to mount over (see the build stage).
# Docker always makes its own copies of these when it runs a container, so a
# local run and the verify gate work without them and can't tell they are
# missing. Look in the image's layers, not a running container, to check.
COPY --from=build /out/etc/resolv.conf /out/etc/hosts /etc/

# Datadog metrics, traces and logs: the Datadog wrapper in cmd/handler/main.go
# sends this extension enhanced metrics and traces, internal/metrics sends it
# the cru.sesv2.* metrics, and it forwards the logs. Lambda starts everything
# in /opt/extensions before the function. Only that folder is copied: the
# image's /opt/datadog_wrapper is a bash script for Java and .NET.
COPY --from=datadog /opt/extensions/ /opt/extensions/

# Where Lambda's own base image keeps the function, so the verify command
# (/var/task/bootstrap -verify, set in cru-terraform) and anyone used to that
# image find it in the same place.
ENV LAMBDA_TASK_ROOT=/var/task
WORKDIR /var/task
COPY --from=build /out/bootstrap /var/task/bootstrap

# The start chain, with no shell anywhere in it:
#
#   secrets exec         puts the app's SSM parameters into the environment,
#                        then becomes the next program
#   /var/task/bootstrap  the function, which talks to the Lambda Runtime API
#
# If secrets can't read the parameters, it exits before bootstrap runs and the
# function fails to start. Keep this line: without it the function starts with
# no SNS topic ARN and no error reporting token.
ENTRYPOINT ["/opt/secrets-lambda-extension/bin/secrets", "exec", "--", "/var/task/bootstrap"]
# Terraform sets the function's image command from its `handler`, which is
# `bootstrap`. That replaces only this line, so Lambda runs
# `/var/task/bootstrap bootstrap`, and the function ignores the extra word (see
# cmd/handler/main.go). This default matches it, so a local run starts the
# same way.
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
