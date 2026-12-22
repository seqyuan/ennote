# Ennote Repository Guardrails

These instructions apply to the entire repository. They are durable engineering
constraints, not a replacement for the local roadmap or detailed design plans.

## Authority and Runtime

- The Worker host is the sole authority for Projects, Sessions, messages, Runs,
  Attention, approvals, Role/model/Provider configuration, SQLite history,
  Workspace files, virtual mounts, artifacts, and delegation state.
- `ennoworker` must remain loopback-only. Do not add account, Relay, Connect
  Token, or cloud-service dependencies to its startup or business request paths.
- `ennogate` owns local browser authentication, static UI serving, Worker process
  supervision, and the optional outbound remote connector.
- Ennote must start, compute, persist, and serve localhost/LAN Web without an
  account or Worker Connect Token. Missing/revoked credentials and cloud, DNS,
  Relay, or object-service failures may disable remote access only.
- Cloud account expiry, suspension, or termination must never stop a Worker,
  cancel a Run, delete local data, or disable localhost/LAN Web.

## Platform Scope

- Ennote ships Linux only: `ennoworker`, `ennogate`, the runner, and the Web UI
  they serve target linux-x64 and linux-arm64. macOS and Windows versions of
  the Worker/gate/runner are not built, published, or supported — this is a
  discipline, not a temporary build omission.
- Do not add darwin/windows build targets, GOOS branches, or platform support
  claims to `scripts/build-workers.mjs`, the release workflow, `bin/ennote.js`,
  README, or the manual. The launcher's first-run download resolves Linux
  artifacts only and must reject other platforms with a clear message.
- The future client app is an intermediate-server design: a device app connects
  through the outbound remote connector/Relay path to a Worker that keeps
  running on Linux. Never port the Worker to the device OS. The direction and
  its design references are recorded in the local roadmap (Platform Scope).
- Deferred work inherits this scope: the keyring resolver (review item M7b)
  targets the Linux Secret Service only, not macOS Keychain or Windows
  Credential Manager.

## Client Architecture

- The V1 client is the local Web UI (Next.js static export served by
  `ennogate`). It is a client of the Worker authority, not a separate business
  system.
- If a native Tauri shell is introduced, it stays in this repository and is a
  native client shell over the same Worker authority. It must not create a
  second Session, Attention, approval, or delegation implementation.
- Web and any native shell must share React components, generated Worker API
  types, domain reducers, cache keys, and durable synchronization semantics.
- Differences belong behind transport or native-capability interfaces.
- Scope every request, response, cache row, subscription, and event by account,
  Worker, and connection generation as applicable. Reject late cross-Worker data.
- Offline App state is read-only in V1. Do not queue stale mutations for replay.

## Future Remote Direction

The planned remote product is an intermediate-server design: a device app and
the Worker host's `ennogate` connector both dial outbound WSS to a public Relay
(Cloudflare-native deployment is the reference option — Workers control plane,
Durable Objects rendezvous, R2 encrypted object bypass). The app runs on device
OSes as a client of the same Worker authority; the Worker itself stays on Linux
(see Platform Scope). The governing draft lives in the local roadmap, which is
not shipped with the repository, so the invariants below stand on their own.
Current design decisions must not conflict with this direction:

- The Relay/cloud is a data plane, never a business authority. Do not design
  features that require cloud services to read, decide, or persist user content
  (prompts, messages, filenames, approvals, model settings, Workspace state).
  Remote payloads must stay opaque to the Relay and end-to-end encryptable
  between app and Worker.
- One synchronization substrate: durable events advancing a replayable cursor,
  plus transient live deltas carrying connection epoch and stream sequence.
  New features (Agent Flow, Attention, delegation) must ride this model — do not
  invent a second notification, progress, or transport channel that a future
  Relay connection cannot multiplex.
- Large binary bodies are designed to bypass the Relay (encrypted object
  transfer with short-lived URLs), not to stream through control-plane frames.
- Remote access is provisioned by credentials (account, Connect Token) that gate
  the remote path only; local execution never depends on them (see Authority
  and Runtime).

## Contracts and Cloud Boundary

- `contracts/openapi.yaml` remains authoritative for Worker business APIs.
  Changing a sampled response shape means updating the handler's sample
  (`ENNOTE_UPDATE_CONTRACT_SAMPLES=1 go test ./internal/api/ -run TestContractSamples`)
  and then `npm run generate:contract-samples`; the sample is what `tsc` checks
  the handler's JSON against, so skipping either step leaves the contract
  unverified for that operation. `npm run check:contract-coverage` (part of
  `lint`) records the sampled operation set in `scripts/contract-coverage.json`
  as a grow-only ratchet: a new sample must be recorded, and a recorded one may
  be deleted only when its operation left the contract.
- EnnoCloud may own account/control and Relay envelope contracts, but Relay
  payloads must remain encrypted and opaque to cloud services.
- Do not import EnnoCloud persistence models into Worker Store/domain code or
  make Worker behavior depend on cloud database state.
- Remote qualification must include a real cloud-unavailable/local-available
  path in addition to remote API and event tests.

## Repository Hygiene

- User-visible copy comes from `t("namespace.key")`, never straight into JSX.
  `npm run lint` enforces this through `scripts/check-hardcoded-copy.mjs`
  against `scripts/hardcoded-copy-allowlist.json`, a recorded-ceiling ratchet:
  wrap a panel's strings, add the keys to both locales, and lower its number.
  `npm run check:copy:list` prints what is still counted where. The list is
  empty, so this is a prohibition rather than a ratchet: new copy either goes
  through `t()` or fails lint.

- Never commit credentials, Provider keys, passwords, activation/reset codes,
  Connect Token plaintext, signing material, or decrypted user content.
- Design plans under `docs/plans/` ARE committed: they are the design record a
  change is reviewed against, and their status words must match the code (a plan
  that says "pending" for shipped work is a defect, not history). Everything else
  under `/docs/` and all of `/doc/` stays local-only — the roadmap, review
  snapshots and working notes. Do not force-add or push those.
- A committed plan records what was decided AND where implementation deviated from
  it, with the reason. Do not quietly rewrite a plan to match the code: the
  deviation is the useful part.
- Keep roadmap priorities in the local roadmap and architecture invariants here.
  Do not treat temporary agent memory as a source of truth.

## Commit and Release Conventions

- Use Conventional Commits with a scoped subject: `feat(chat):`, `fix(worker):`,
  `refactor(settings):`, `perf(chat):`, `test(e2e):`, `docs:`, `chore:`. One
  logical change per commit.
- Scope `git add` to the exact files of that change and commit them separately.
  Never use `git add -A` / `git commit -a` to sweep unrelated workspace state
  (including pre-existing work-in-progress) into a commit.
- Keep coupled files in the same commit so each commit is self-consistent:
  a `contracts/openapi.yaml` change ships with its regenerated
  `lib/worker-api.gen.ts` and the Go/TS code that consumes it. If a commit does
  not typecheck/build on its own, it is not ready to commit.
- The message-timeline projection (`lib/chat-messages.ts`) and its consumers
  (`hooks/useChatController.ts`, `hooks/useSessionStore.ts`) are streaming hot
  paths. Perf/refactor changes there must ship with the unit tests that pin
  reference-preservation semantics (`tests/unit/chat-messages.test.ts`).
- Never commit generated/build artifacts: `worker/`, `out/`,
  `ennoworker/ennogate`, `ennoworker/ennoworker` are gitignored and produced at
  release time.
- Releases: bump `version` in `package.json` (and `package-lock.json` via
  `npm install --package-lock-only`) plus `info.version` in
  `contracts/openapi.yaml`, commit as
  `chore: bump version to X.Y.Z (<short summary>)`, and create an annotated tag
  `vX.Y.Z` with a one-line summary. Verify with
  `npm run lint && npm run typecheck && npm test && npm run test:go && npm run build`
  before tagging; run `npm run test:e2e` when the change touches rendering or
  session behavior. `npm run release:prepare` builds the distributable worker
  binaries.
- A tag must be an ancestor of `origin/main` before it is pushed; `release.yml`
  refuses to publish otherwise. Push `main` first, then the tag.
- Do not move or reuse a published tag unless its release produced nothing — no
  npm version, no GitHub Release, no attestation. Otherwise cut a new version.
  Re-pushing a moved tag needs `--force`, and anyone who already fetched it keeps
  a stale copy.

## Release Pipeline

- `npm publish` is asynchronous. The registry accepts the upload, answers that the
  package is being processed, and makes the version visible minutes later. Any
  step that verifies a publish must poll with a bounded timeout. A single check
  races the registry and fails a release whose publish already succeeded.
- Keep the publish step idempotent (skip a version that already exists). It is
  what lets a failed job be re-run to finish the steps that follow it —
  attestation and the GitHub Release.
- `npm publish --provenance` requires `repository.url` in `package.json` to match
  the GitHub repository the workflow runs in, or the registry rejects the upload
  with `E422` after signing has already succeeded. Keep
  `repository`/`homepage`/`bugs` populated.
- Release artifacts are attested: `actions/attest-build-provenance` covers the
  worker binaries and `SHA256SUMS`, npm provenance covers the tarball. Verify a
  downloaded artifact against the repository before trusting it. Do not weaken
  these steps to make a release go through.
- **Resolved (2026-11-13).** The source repository is now public, so GitHub signs
  provenance for workflows here. `npm publish` runs with `--provenance` (the
  tarball is signed), and the worker binaries + `SHA256SUMS` are attested in this
  repository directly. The `seqyuan/ennote-bin` mirror is kept because the
  launcher's first-run download defaults there (`bin/ennote.js`), and it is
  attested there too (verify with `gh attestation verify <file> --repo
  seqyuan/ennote-bin`).
- A pipeline message that names a cause must derive it from observed state. A
  diagnostic that guesses — "probably staged 2FA" — sends the maintainer down the
  wrong path. Print the registry's answer and what was actually attempted.
