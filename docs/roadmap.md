# Strategic Product Roadmap — Pass 13+ (v0.10.0+)

This project is released under the [Unlicense](https://unlicense.org).

**Scope:** DevSecOps hardening, verification & coverage depth beyond statement coverage, core engine improvements, and high-value Terraform/OpenTofu platform capabilities for `terraform_ast` (`tfastdiff`).

**Baseline (`v0.10.0`):** Single-source build-stamped versioning (`internal/version`, `tfastdiff --version`, `tfastdiff version`, LSP `serverInfo.version`, SARIF `tool.driver.version`, Makefile & Docker OCI labels), 100.0% statement coverage across all Go packages, 0 linter/race/vulnerability issues, 31 native Go fuzz targets, and Lean 4 formal proofs for verdict safety.

---

## 0. Prioritization Model

| Priority | Meaning |
| :--- | :--- |
| **P0** | Security, supply-chain, or CI-gate gap (DevSecOps blocker); resolve first. |
| **P1** | High-impact correctness, coverage depth, or reliability improvement. |
| **P2** | Material functionality or developer-experience enhancement with a clear implementation path. |
| **P3** | Strategic platform/ecosystem capability; pursue after P0–P2. |

---

## 1. DevSecOps & Supply-Chain Hardening

| ID | Pri | Area | Gap & Actionable Resolution |
| :--- | :---: | :--- | :--- |
| **SEC-1** | **P0** | `pkg/encryption` | **Upgrade KDF to Argon2id, authenticate headers as GCM AAD, zeroize key material, and eliminate CLI secret exposure.** `deriveKey` currently uses a custom 1,000-round SHA-256 loop without GCM Additional Authenticated Data (AAD) over `magic+salt+nonce`. Implement versioned envelope `TFENC2` using `golang.org/x/crypto/argon2` (`IDKey`), bind header bytes as AAD, wipe derived keys after `Seal`/`Open`, retain `TFENC1` backward-compatible decryption, and accept passphrases via `--password-file` / env var / stdin instead of command-line flags (preventing `/proc/<pid>/cmdline` leakage). |
| **SEC-2** | **P0** | `pkg/webhook` | **Add SSRF protection, HMAC-SHA256 payload signing, retries, and concurrency safety.** `pkg/webhook` uses a bare `http.Client` with no IP/metadata SSRF guard (unlike `pkg/registry`), no redirect ceiling, no `X-Tfastdiff-Signature-256` HMAC header for receiver verification, and mutates `defaultClient` in `SetDefaultTimeout` without synchronization. Share the SSRF-hardened dialer from `pkg/registry`, guard `defaultClient` with `sync.RWMutex`, enforce a redirect limit, add optional `--webhook-secret-env` HMAC signing, and retry transient `429`/`5xx` responses with bounded backoff. |
| **SEC-3** | **P0** | `pkg/hooks` | **Enforce context timeouts and environment isolation for pre/post hooks.** `hooks.Run` invokes `exec.Command` with no `context.Context` or timeout (a hung hook stalls CI indefinitely and ignores `SIGINT`/`SIGTERM`) and passes the full `os.Environ()` (risking secret leakage of `AWS_*`, `GOOGLE_*`, `GITHUB_TOKEN`). Switch to `exec.CommandContext`, add `--hook-timeout`, propagate `ctx` from `signal.NotifyContext`, and add an opt-in `--hook-env-allowlist` (stripping sensitive cloud tokens by default when enabled). |
| **SEC-4** | **P0** | `.github/workflows/ci.yml`, `Dockerfile` | **Harden CI/CD & container supply chain (SLSA / SBOM / Cosign / digest pinning).** Pin `Dockerfile` base images (`golang:*-alpine@sha256:...`, `gcr.io/distroless/static-debian12:nonroot@sha256:...`) and GitHub Actions in `ci.yml` to immutable commit SHAs (with `# vX` comments for Dependabot). Replace unverified `curl ... elan-init.sh \| sh` in `formal-proof` with a checksum-verified release archive or pinned action. Add `govulncheck`, `deadcode`, `scripts/oracle_verify.py --skip-upstream`, **Trivy/Grype** container vulnerability scanning (fail on `HIGH`/`CRITICAL`), **SPDX SBOM** (`sbom: true`), **SLSA Build Provenance** (`provenance: mode=max`, `actions/attest-build-provenance`), and **Cosign** keyless signing before pushing images to GHCR. |
| **SEC-5** | **P1** | `Dockerfile`, `Makefile`, CI | **Reproducible release pipeline with signed checksums.** Add `org.opencontainers.image.revision` and `org.opencontainers.image.created` build args to `Dockerfile`, add a tag-triggered release workflow (`v*`) using GoReleaser (cross-compiled `linux`/`darwin`/`windows` `amd64`/`arm64` binaries built with `-trimpath` and stamped via `internal/version.Version`, SHA-256 `checksums.txt`, Cosign signatures, and SPDX SBOMs), and re-enable automated `pull_request` / `push` CI triggers on `main`. |

---

## 2. Coverage, Fuzzing & Formal Verification Depth

Statement coverage is enforced at **100.0%** across every package; the next tier targets **semantic, branch, mutation, concurrency, and formal coverage** where statement coverage alone cannot catch defects.

| ID | Pri | Area | Gap & Actionable Resolution |
| :--- | :---: | :--- | :--- |
| **COV-1** | **P1** | `pkg/*` Fuzzing | **Close the 8-package fuzzing gap (31 → 40+ targets).** Add seeded Go fuzz targets for every remaining package that parses or transforms input: `pkg/drift` (`FuzzLoadSnapshot`, `FuzzCompareSnapshots`), `pkg/crossplane` (`FuzzLoadComposition`, `FuzzLoadClaim`), `pkg/encryption` (`FuzzDecryptRoundTrip`), `pkg/hooks` (`FuzzRunPhase`), `pkg/lock` (`FuzzReadInfo`), `pkg/modulegraph` (`FuzzTopologicalOrder`), `pkg/visualize` (`FuzzRenderTransition`), `pkg/webhook` (`FuzzNotifyPayload`), and `pkg/diff` (`FuzzCompareStreamContext` cancellation invariants). |
| **COV-2** | **P1** | Concurrency & Leaks | **Automated goroutine-leak and parallel `-race` stress tests.** Add `go.uber.org/goleak` verification across `pkg/diff` (`CompareStreamContext` early cancel), `pkg/lsp`, `pkg/blastradius`, `pkg/gitops`, and `cmd/tfastdiff` tests, plus high-contention `-race` tests exercising `recreation.ProviderSchemas.ExtractForceNewDescriptors`, `recreation.DynamicHazardRegistry`, `ast.moduleCache`, `webhook.Notify`/`SetDefaultTimeout`, and `lock.AcquireWithTimeout`. |
| **COV-3** | **P1** | `pkg/diff`, `pkg/wrapper`, `pkg/policy` | **Branch & mutation testing gate.** Run mutation testing (`gremlins` / `go-mutesting`) on the core decision engines (`pkg/diff`, `pkg/wrapper`, `pkg/policy`, `pkg/semverutil`) to identify surviving mutants (e.g., inverted boundary comparisons `<` vs `<=`, skipped `ForceNew` promotions, or policy precedence edge cases) and lock them with targeted table-driven tests. |
| **COV-4** | **P1** | `lean/DiffVerdict.lean` | **Extend Lean 4 formal proofs to upgrade-path planning, semver intervals, and policy gates.** Model and prove: (a) `planner.AnalyzeUpgradePath` contiguous safe-harbor selection (`RecommendedVersion` is always the maximal prefix with `TotalBreaking == 0` and never jumps past a breaking or downgrade step), (b) `semverutil.ParseConstraintRange` interval monotonicity and upper-bound narrowing soundness, and (c) `policy.Evaluate` fail-closed override invariance (`len(PolicyViolations) > 0 => exit 1`). |
| **COV-5** | **P2** | `scripts/oracle_verify.py`, `test/terratest` | **Expand golden and live-module oracle coverage.** Add AzureRM CAF/AKS, OpenTofu (`encryption {}`, `removed { for_each }`, `ephemeral`), and multi-hop `--upgrade-path` assertions to `scripts/oracle_verify.py` and `test/terratest`, plus negative golden tests validating exit codes (`0`, `1`, `2`) across all subcommands (`drift`, `crossplane`, `claim`, `encrypt`/`decrypt`, `--stream`). |

---

## 3. Core Functionality Improvements

| ID | Pri | Area | Gap & Actionable Resolution |
| :--- | :---: | :--- | :--- |
| **FUNC-1** | **P1** | `pkg/ast`, `pkg/diff` | **Recursive diffing of local nested child modules (`./modules/*`).** `diff.Compare` currently diffs child `module {}` declarations syntactically (`source`, `version`, `count`, `for_each`). When a module refactors an internal submodule (`./modules/iam`), breaking resource shifts or ForceNew edits inside that local submodule are not propagated upward. Add bounded recursive inspection (`--max-depth`) for relative local module calls and surface transitive `AddressShift` / `ResourceForceNew` hazards with full module-path addresses (`module.iam.aws_iam_role.this`). |
| **FUNC-2** | **P1** | `pkg/eval`, `pkg/blastradius` | **Evaluate consumer `.tfvars` / `*.auto.tfvars` against upstream `validation {}` and `nullable = false`.** Extend `pkg/blastradius` and `pkg/eval` to load consumer variable assignment files (`terraform.tfvars`, `*.auto.tfvars`, `*.tfvars.json`) and evaluate upstream variable `validation { condition = ... }` expressions and `nullable = false` checks statically, turning `WARNING` validation changes into high-confidence consumer `CRITICAL` findings when a consumer value actually fails the new rule. |
| **FUNC-3** | **P2** | `pkg/codemod` | **Complex-type `--fix` synthesis and automated `--update-pin`.** Currently `--fix` exits with code 2 for non-primitive required inputs (`list`, `set`, `map`, `object`). Synthesize deterministic, HCL-formatted placeholders (`[]`, `{}`, nested object skeletons with `optional()` defaults respected) and add `--update-pin` to automatically bump `version = "..."` or `?ref=...` in wrapper `module {}` blocks when `CanSafelyUpdate == true` (with `--fix-preview` unified diff support). |
| **FUNC-4** | **P2** | `pkg/lsp` | **IDE Language Server parity (`Incremental Sync`, `hover`, `definition`, live upstream diagnostics).** Upgrade `textDocumentSync` from Full (`1`) to Incremental (`2`), implement `textDocument/hover` (displaying upstream variable types, defaults, deprecation status, and ForceNew warnings), `textDocument/definition` & `documentSymbol`, `workspace/didChangeWatchedFiles` cache invalidation, and asynchronous cached upstream diff diagnostics inside the editor. |
| **FUNC-5** | **P2** | `pkg/recreation`, `pkg/registry` | **Authenticated private registry & local `tofu`/`terraform` schema discovery.** Support opt-in private registry authentication (`TF_TOKEN_*` and `~/.terraform.d/credentials.tfrc.json`, redacted from logs and never sent across redirect hosts), gzip-compressed `--provider-schema-url` responses, and an opt-in `--discover-provider-schemas` fallback that runs `terraform providers schema -json` (or `tofu`) when `.terraform/` is already initialized. |
| **FUNC-6** | **P2** | `pkg/ast`, `pkg/diff` | **Cross-file `locals` and `data` ForceNew taint propagation.** `buildForceNewReferenceSets` currently traces direct 1-hop `local.<name>` and `data.<type>.<name>` references into ForceNew attributes. Extend it to a multi-hop fixpoint across chained locals (`local.a -> local.b -> resource.cidr_block`) so multi-stage refactors cannot hide ForceNew churn. |

---

## 4. High-Value Feature Enhancements (Modern IaC & Platform DevOps)

| ID | Pri | Area | Enhancement & Value |
| :--- | :---: | :--- | :--- |
| **FEAT-1** | **P1** | `pkg/ast`, `pkg/diff` | **Terraform 1.10+ / 1.11+ `ephemeral` resources & write-only (`*_wo`) attributes.** Parse `ephemeral "<type>" "<name>" {}` blocks, `ephemeral = true` on `variable` and `output` blocks, and write-only attribute version triggers (`*_wo_version`). Flag breaking transitions (`ephemeral: false -> true` breaking consumers storing values in state, non-ephemeral outputs referencing ephemeral values, and write-only version drifts). |
| **FEAT-2** | **P2** | `pkg/ast`, `pkg/diff` | **Provider lockfile (`.terraform.lock.hcl`) auditing.** Parse `.terraform.lock.hcl` to detect provider version incompatibilities against upgraded upstream `required_providers`, unexpected provider registry source changes, and missing multi-platform `h1:`/`zh:` checksums (catching CI/CD cross-platform breaks and supply-chain tampering early). |
| **FEAT-3** | **P2** | `pkg/drift`, `pkg/recreation` | **Live Terraform state (`terraform.tfstate`) & Plan JSON v1.2 `moved {}` verification.** Extend `drift` and `golden-plan` verification to directly ingest Terraform state JSON (`version: 4`) and Plan JSON (`format_version: 1.2`) so `tfastdiff` can verify that every synthesized or declared `moved {}` block maps an existing state address cleanly and flag orphaned state instances before `terraform apply`. |
| **FEAT-4** | **P2** | `pkg/ast`, `pkg/diff` | **Terraform Stacks (`.tfcomponent.hcl`, `.tfdeploy.hcl`) & OpenTofu dynamic `import`/`removed` `for_each`.** Support inspecting Terraform Stacks component/deployment declarations (`component`, `provider`, `deployment` blocks) and OpenTofu dynamic `for_each` inside `import {}` and `removed {}` blocks. |
| **FEAT-5** | **P2** | GitHub Action & PR UX | **First-class reusable GitHub Action (`action.yml`) & PR comment/Step Summary renderer.** Ship a pinned container-based `action.yml` with `--pr-summary` (emitting collapsible GitHub-flavored Markdown with safety-score badges, remediation patches, and `GITHUB_STEP_SUMMARY` integration) plus native SARIF upload for GitHub Code Scanning. |
| **FEAT-6** | **P3** | Observability & Governance | **Structured CI telemetry & fleet upgrade reporting.** Add an optional `--metrics-out <path>` JSON summary (inspection duration, L1/L2 cache hit ratio, registry retries, finding severity distribution) and a multi-repo `tfastdiff fleet` aggregator for platform teams tracking wrapper version debt and recreation risk across dozens of repositories. |
