# Working in this repo (for coding agents)

This repository is **`cru-ses-processor`** — a single AWS Lambda (container
image) that consumes every SES notification Cru sends, and does two things with
each one:

1. **Re-publishes it to the `all-ses-events-filterable` SNS topic** with the
   notification's interesting fields lifted into SNS **message attributes**, so
   other apps can subscribe with a filter policy instead of receiving everything.
   That republishing is the reason this app exists; `README.md` documents the
   attribute contract, and other teams' filter policies depend on it.
2. **Sends Datadog distribution metrics** — `cru.sesv2.bounce`,
   `cru.sesv2.complaint`, `cru.sesv2.delivery` — tagged by sender, recipient
   domain, subject, bounce type and so on.

It is a **handler invoked by an event**, not a web server with a port. There is
no HTTP surface and no URL.

## The loop

The app is **Go** (the version is pinned in `.tool-versions` and `go.mod`). The
image builds with the `lambda.norpc` tag, so build, test and lint with it too.

- **Unit tests are the loop**: `go test -tags lambda.norpc -race ./...`. The
  suite is offline and fast. The sample notifications are in `testdata/`.
- **Lint**: `golangci-lint run` (settings in `.golangci.yml`, version in
  `.tool-versions`). CI runs lint, build and test together.
- **Build the image**: `./build.sh` (reads the Go version from
  `.tool-versions`). Pass extra flags through `$DOCKER_ARGS`.

Where things are:

- `cmd/handler/` is the function. `main.go` wires it up, `handler.go` handles
  one SNS event, `errors.go` reports errors.
- `internal/sesmessage/` reads the SES notification and builds the SNS message
  attributes. **This is the public contract.**
- `internal/metrics/` builds the Datadog metrics and their tags, and writes
  them to the Datadog extension as DogStatsD packets. It writes the packets
  itself, because each point carries the time the mail was sent, and Datadog's
  Go Lambda library drops that timestamp when the extension is running.

The image runs `cmd/handler` as `/var/task/bootstrap` on Google's distroless
`static-debian13:nonroot` base, which has no shell, no package manager and no C
library. The Dockerfile's `ENTRYPOINT` is `secrets exec -- /var/task/bootstrap`:
the secrets-lambda-extension's binary loads the app's SSM parameters into the
environment, then becomes the function. If it can't load them, the function
fails to start. Keep that line. Terraform sets the image command to `bootstrap`
(the function's `handler`), so on Lambda the function starts as
`/var/task/bootstrap bootstrap` and ignores that word. Keep it ignoring it.

Four things in the Dockerfile will bite you:

- **Nothing in the final image can be a script.** It has no shell, so no
  wrapper scripts, no `RUN` in the last stage, and no
  `docker run --entrypoint sh` to look around.
- **Keep the Datadog tag's `-alpine` suffix.** The plain tag is linked to glibc,
  which this base does not have. That extension cannot start, and an extension
  that cannot start fails the function's init.
- **`secrets` is built from source** at the version `go.mod`'s `tool` line pins.
  Move it with `go get -tool github.com/CruGlobal/secrets-lambda-extension@<version>`,
  not in the Dockerfile. Dependabot's Go updates bump it like any module.
- **Keep `/etc/resolv.conf` and `/etc/hosts` in the image.** Lambda mounts its
  own copies over them at start (AWS calls them "required paths"), and it can
  only do that if the image already has them. Distroless has neither, so the
  build stage makes them: an empty `resolv.conf` and a `hosts` with the
  localhost lines. The first distroless release left them out. With no
  `hosts`, `localhost` went to DNS, and inside our VPC that lookup returns an
  address that never answers. The Datadog wrapper calls `localhost:8124` at
  start, so every cold start hung until the 10s init timeout, and the events
  were dropped. Docker always adds its own copies when it runs a container, so
  local runs, the emulator and the verify gate all work without them. To check,
  look in the image's layers (`docker save`, then list the layer tars), not
  inside a running container.

To run the image locally, use AWS's Lambda Runtime Interface Emulator. The image
has no emulator (and no shell) of its own, so mount one in. Start `bootstrap`
directly, which skips the secrets step, and hide the Datadog extension; both
need AWS:

```sh
# Once: download the emulator into your home folder. Colima shares only your
# home folder with containers, so a mount from anywhere else comes up empty.
mkdir -p ~/.aws-lambda-rie && curl -Lo ~/.aws-lambda-rie/aws-lambda-rie \
  https://github.com/aws/aws-lambda-runtime-interface-emulator/releases/latest/download/aws-lambda-rie-x86_64 \
  && chmod +x ~/.aws-lambda-rie/aws-lambda-rie

DOCKER_ARGS="--load -t cru-ses-processor" ./build.sh
docker run --rm --platform linux/amd64 -p 9000:8080 \
  -v ~/.aws-lambda-rie:/aws-lambda --tmpfs /opt/extensions \
  --entrypoint /aws-lambda/aws-lambda-rie cru-ses-processor /var/task/bootstrap bootstrap

# In another terminal: wrap a sample notification in an SNS event and send it.
jq '{Records: [{Sns: {Message: tojson}}]}' testdata/delivery.json > /tmp/event.json
curl -XPOST localhost:9000/2015-03-31/functions/function/invocations -d @/tmp/event.json
```

Keep `--tmpfs /opt/extensions`: with the Datadog extension present, the emulator
never finishes a call. Read the container's logs if a call seems to hang. With
no AWS credentials the call fails at the SNS publish after a few seconds, which
still shows the handler ran.

Keep `bootstrap -verify` working: it is the release-candidate verify command
(see below), and `cru-terraform` names it.

## How this app ships

This repo is on **pipeline v2**: build one environment-neutral image, then
promote **that exact digest**. There is **no `staging` branch, no `On Staging`
label, and no merge-bot** — if you see those referenced anywhere, the reference
is stale.

1. **Work on a branch** off `main` and open a **Pull Request** back to `main`.
   PRs are **squash-merged with auto-merge** once the required checks pass.
2. **The PR title must be a Conventional Commit** (`fix(handlers): …`) — it
   becomes the squash commit subject, and the **Validate PR Title** check
   enforces it. The history *before* onboarding is free-form; that is history,
   not a precedent.
3. **Builds do not happen on push.** `.github/workflows/pipeline-v2.yml` runs on
   a **nightly-if-changed cron at 05:00 UTC** (midnight EST / 1am EDT) and on
   manual **`workflow_dispatch`**. A build produces a candidate image tagged
   `candidate-<yyyy-mm-dd>-<n>`. If `main` hasn't moved, the build reuses the
   existing candidate.
4. **Promotion to production and rollbacks** are Actions in
   [`cru-deploy`](https://github.com/CruGlobal/cru-deploy) — not workflows in
   this repo — started with `cru app promote -n cru-ses-processor` /
   `cru app rollback -n cru-ses-processor <release>`. The CLI signs you in with
   Okta and sends the request through the deploy gate, which allows it only for
   the developers listed in this app's Terraform; push access to this repo does
   not count. Merging to `main` deploys nothing by itself.
5. **`release-*` image tags are permanent.** The ECR lifecycle policy claims
   every release-carrying digest ahead of every expiry rule, so any promoted
   image stays pullable and rollback targets never age out.
6. Deploy, promote, rollback and failure notifications go to Slack
   **#devops-notifications**.

### This app is STAGE-LESS — candidates are VERIFIED, not deployed

Most v2 apps gate a candidate by deploying it to a stage environment and having
a human look at it. **This app has no stage environment, on purpose**, so it
carries `RcMode: "verify"` instead:

- **Why there is no stage.** The only thing that invokes this function is the
  **production** SES notification stream — the `all-ses-events` SNS topic in
  us-east-1, plus a cross-region subscription to the us-west-2 topic that
  carries escom's SES traffic. There is no second, non-production SES stream to
  point a stage copy at, and a stage function subscribed to the production topic
  would double-publish every event onto `all-ses-events-filterable` and
  double-count every Datadog metric. So `cru-terraform` has **`prod/` only** —
  the missing `stage/` directory is the design, not an omission.
- **What the gate actually does.** `deploy-candidate` pulls the candidate image
  by digest and runs the app's `VerifyCommand` inside it,
  `/var/task/bootstrap -verify`, with **no environment, no secrets, no network
  configuration**, and a hard 120s cap. A clean exit marks the candidate
  promotable and writes the same release-candidate ledger row a stage deploy
  would.
- **What it covers:** the binary is in the image and runs there, and the real
  handler turns a sample delivery notification into one SNS publish, with the
  SNS client and the metrics replaced by stand-ins (`verify` in
  `cmd/handler/main.go`). That catches a broken build, a missing or misplaced
  binary, and a binary built for the wrong platform.
- **What it does NOT cover:** the image's start chain (the gate replaces the
  entry point, so `secrets exec` and the Datadog extension never run), the SNS
  wiring, the IAM role, the SSM-injected secrets, the VPC and DNS (Docker
  creates `/etc/resolv.conf` and `/etc/hosts` itself, but Lambda needs them in
  the image), Datadog delivery, or whether a real notification is handled
  correctly. **A verify pass is a boot check, not an integration test.** If a
  change touches the SNS contract in `internal/sesmessage`, the unit tests are
  the only gate that will notice. Write them.
- **Promote is a deliberate human step.** Nothing auto-promotes. Because the
  gate is weaker than a stage soak, "promote it and watch Datadog" is part of
  the procedure, not an afterthought: after a promote, check the
  `cru.sesv2.*` metrics are still arriving.

### No database migrations

Structurally none: `aws/lambda/app` has no migration mechanism, so every promote
reports `rollback-safe (no database migrations)`. Nothing to configure.

## Infrastructure & secrets

- **All infrastructure lives in `cru-terraform` under
  `applications/cru-ses-processor/`** — the app level (ECR repo, repo posture and
  ruleset, Datadog software catalog entry) and **`prod/` only** (the function,
  its IAM, the SNS permissions and subscriptions, the SSM parameters). Don't
  hand-write cloud resources.
- **Runtime environment variables**, all injected at runtime, never baked:
  - Set by Terraform: `SNS_SES_EVENTS_FILTERABLE_ARN` (the publish target),
    `SNS_ALL_SES_EVENTS_ARN`, `PROJECT_NAME` and `ENVIRONMENT` (the module
    force-sets those two), the `DD_*` extension variables, and `CRU_FLAGS_URL`.
    `ROLLBAR_ENDPOINT` is the full item URL error reports are posted to,
    trailing slash kept (`.../api/1/item/`). Errors are reported only when both
    it and `ROLLBAR_ACCESS_TOKEN` are set, so nothing is reported locally or in
    CI.
  - Injected from SSM by `secrets exec`, the image's entry point:
    `ROLLBAR_ACCESS_TOKEN`.
  - Baked into the image: **`DD_VERSION` and `GIT_SHA` only.** They are the
    build's identity (error reports send `GIT_SHA` as their code version), and
    the reason the same bytes can run anywhere.
- **Never bake an environment into the image.** The Dockerfile deliberately no
  longer declares `PROJECT_NAME`, `ENVIRONMENT` or `BUILD_NUMBER` build args;
  re-adding any of them breaks build-once/promote.
- **Every build input is pinned**: the Go toolchain (`.tool-versions`), the Go
  modules (`go.mod` and `go.sum`, which also pin the `secrets-lambda-extension`
  the image builds from source), the distroless base and the Datadog
  `lambda-extension` image (both by digest).
  Keep it that way: an unpinned input means two builds of the same commit can
  produce different runtimes, which is exactly what promoting a digest is meant
  to rule out. This is on purpose, and it is where this Dockerfile differs from
  the `cru-app-template` Go stack, which tracks the latest extensions.
- **The base stays patched through Dependabot.** Under build-once a new base
  reaches production only with a commit, so Dependabot's docker PRs (the
  distroless digest and the Datadog extension) are how fixes arrive. The base
  holds six Debian data packages and no code, so there is little to fix.
- **Datadog's `runtime` tag shows as unknown.** The extension reads it from
  `AWS_EXECUTION_ENV` or the OS release file, which this base doesn't give it,
  and it logs `Failed to read os-release file or extract runtime` at start.
  That is expected. Don't fake the variable: it would be untrue of the image.
- **`lint-and-build` (in `.github/workflows/ci.yml`) and `Validate PR Title`
  are required status checks**, declared in `cru-terraform`, not here. Renaming
  either job silently drops the gate.
- **Never commit secrets.** To run against a real environment's values, use
  `cru app impersonate -n cru-ses-processor -e production -- <command>`.

## Leftovers you can ignore

- **The `master` and `staging` branches are dead.** The default branch is
  `main`. `master` is a pre-rename leftover and `staging` is a merge-bot-era
  leftover; nothing builds, deploys or reports from either. Don't target them,
  don't "fix" them, don't resurrect them.
- **`.github/merge-bot.yml` was deleted** during onboarding. The v1
  `github-merge-bot` App acted on the `staging` branch and the `On Staging`
  label, neither of which exists under v2. Do not re-add the file: its
  *presence* is the one thing that could switch the App back on.
- **The v1 workflow, `.github/workflows/build-deploy-lambda.yml`, is gone.**
  `pipeline-v2.yml` is the only build. Don't bring back a push-triggered one.
- **Commit history before onboarding is not Conventional Commits**, and there
  is no release-please here. v2 versions releases with `release-*` image tags
  and the deployments ledger.
- **The image was on Lambda's `provided:al2023` base until the distroless
  move.** Old commits mention `AL2023_RELEASE`, `dnf upgrade`,
  `/lambda-entrypoint.sh`, `secrets-wrapper` and the alpine stage that
  downloaded it. None of that exists any more.
- **The app was Node.js until the Go rewrite.** Old commits, PRs and Dependabot
  alerts mention `handlers/process-message.js`, jest, esbuild and npm. None of
  that exists any more.

## If you're not sure what to do

- **Keep changes small and on a branch.** Open a PR; don't push to `main`.
- **Treat the SNS message-attribute contract as public API.** Other teams'
  subscription filter policies read it, and a renamed or dropped attribute
  silently stops delivering their mail events. Add attributes; don't rename.
- **Don't invent infrastructure.** New topic, secret, or permission? That is a
  `cru-terraform` change — say so rather than configuring AWS by hand.
- **Don't add a stage environment to "fix" the missing one.** Verify mode is
  only valid in the app's `prod` directory, and a `stage/` directory would fight
  the prod one over the same app-info row. If stage genuinely becomes possible
  (a separate non-production SES stream), that is a DevOps conversation, not a
  Terraform copy-paste.
- **Ask about intent, not plumbing.** "What should happen to this event?" is a
  great question; make the technical calls yourself with sensible defaults.
- **Confirm before anything outward-facing or hard to undo** — pushing, opening
  PRs, promoting, deleting things.

Pipeline contract and rationale:
[`cru-deploy` → `docs/pipeline-v2.md`](https://github.com/CruGlobal/cru-deploy/blob/main/docs/pipeline-v2.md).
