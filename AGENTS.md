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

The image runs `cmd/handler` as `bootstrap` on Lambda's OS-only runtime. That
runtime has no exec wrapper, so the Dockerfile's `ENTRYPOINT` starts the
secrets wrapper itself, and the wrapper then starts the function. Keep that
line. To run the image locally, skip the wrapper, which needs AWS access:

```sh
docker run --rm -p 9000:8080 --entrypoint /lambda-entrypoint.sh <image> bootstrap
```

The Datadog extension in the image has no API key locally, so an invoke through
that emulator does the work and then hangs. Read the container's logs instead of
waiting for the reply.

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
- **What it does NOT cover:** the SNS wiring, the IAM role, the SSM-injected
  secrets, the VPC, Datadog delivery, or whether a real notification is handled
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
  - Injected by the secrets wrapper from SSM: `ROLLBAR_ACCESS_TOKEN`.
  - Baked into the image: **`DD_VERSION` and `GIT_SHA` only.** They are the
    build's identity (error reports send `GIT_SHA` as their code version), and
    the reason the same bytes can run anywhere.
- **Never bake an environment into the image.** The Dockerfile deliberately no
  longer declares `PROJECT_NAME`, `ENVIRONMENT` or `BUILD_NUMBER` build args;
  re-adding any of them breaks build-once/promote.
- **Every build input is pinned**: the Go toolchain (`.tool-versions`), the Go
  modules (`go.mod` and `go.sum`), the alpine stage, the
  `secrets-lambda-extension` release and the Datadog `lambda-extension` image.
  Keep it that way: an unpinned input means two builds of the same commit can
  produce different runtimes, which is exactly what promoting a digest is meant
  to rule out. This is on purpose, and it is where this Dockerfile differs from
  the `cru-app-template` Go stack, which tracks the latest extensions.
- **The final stage upgrades its OS packages to a minimum Amazon Linux 2023
  release** (`AL2023_RELEASE` in the Dockerfile), because the Lambda base image
  trails Amazon Linux security fixes. The `lambda/provided:al2023` base tag
  floats, so this is a floor, not a pin. Dependabot cannot see
  `AL2023_RELEASE`: bump it by hand when Inspector reports Amazon Linux
  packages with a fix available.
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
