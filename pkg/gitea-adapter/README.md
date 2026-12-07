# `pkg/gitea-adapter`

Pure-Go, **zero-`os/exec`** Gitea HTTP REST API shared library for the Next-Gen Distributed AIOps Platform (`module github.com/discover-aiops/aiops/pkg/gitea-adapter`, Go `1.26`).

## Purpose & Architecture

`pkg/gitea-adapter` enforces compile-time and runtime least-privilege separation between read-only Gitea access and mutating Git/PR operations, while trusting the platform's self-signed Root CA (`aiops-root-ca-pub`) over TLS 1.2+:

```text
services/incident-engine  ──▶ RepoReader (strictly read-only; NewReadOnlyClient / WrapReadOnly)
services/a2a-sync-agent   ──▶ RepoPROpener (embeds RepoReader; branch/file/PR/status mutations)
services/adk-orchestrator ──▶ RepoPROpener + gitea_init helpers (bootstrap + webhook HMAC-SHA256)
```

### Key Architectural Guarantees
- **Zero `os/exec` git CLI**: Every repository, branch, file, PR, merge, revert, cherry-pick, tag, webhook, and commit-status operation uses the Gitea HTTP REST API (`code.gitea.io/sdk/gitea`), verified by `isolation_test.go`.
- **Custom CA TLS Trust (Never Skips Verification)**: `NewCustomCAHTTPClient` trusts `aiops-root-ca-pub` PEM certificates on top of the system pool with TLS 1.2 minimum and `InsecureSkipVerify: false`, always passed to `gitea.NewClient` via `gitea.SetHTTPClient`.
- **Compile-Time + Runtime Read-Only Isolation**: `NewReadOnlyClient` and `WrapReadOnly` return an unexported `readOnlyClient` implementing ONLY `RepoReader` — even a runtime type assertion to `RepoPROpener` returns `false`.
- **Offline Testing**: `MemoryMock` implements the complete `RepoPROpener` (and `RepoReader`) contract in memory with full mutex protection for `-race`-clean unit tests across downstream services.

## Exported Surface

| File | Key Exported Symbols |
| :--- | :--- |
| `reader.go` | `RepoReader`, `RepoSummary`, `CommitSummary`, `CommitDiff`, `PullRequestSummary`, `CommitStatus`, `ErrNotFound`, `ErrMergeConflict`, `ErrInvalidArgument`, `ErrInvalidCAPEM`, `ErrBasicAuthRequired` |
| `pr_opener.go` | `RepoPROpener`, `BlankRepoMode` (`BlankRepoMinimal`, `BlankRepoEmpty`), `MergeStyle` (`MergeStyleMerge`, `MergeStyleSquash`, `MergeStyleRebase`), `ReviewState` (`ReviewStateApprove`, `ReviewStateRequestChanges`, `ReviewStateComment`), `CreateBlankRepoOptions`, `FileChange`, `OpenFixPROptions`, `CommitStatusInput` |
| `client.go` | `Config`, `Client`, `NewClient`, `NewReadOnlyClient`, `WrapReadOnly`, `NewCustomCAHTTPClient`, `NewCustomCAHTTPClientFromFile` |
| `gitea_init.go` | `DefaultCacheOrg`, `OrgSummary`, `AdminTokenOptions`, `AdminTokenResult`, `EnsureOrganization`, `EnsureAdminToken`, `EnsureRunnerRegistrationToken`, `BuildImagePullSecretDockerConfigJSON`, `ComputeWebhookSignature`, `VerifyWebhookSignature` |
| `mock.go` | `MemoryMock`, `NewMemoryMock` |

## Configuration & Environment

Consumers configure `Config` dynamically from environment variables (never hardcoding a domain):
- `BaseURL`: e.g., `https://gitea.${AIOPS_BASE_DOMAIN}`
- `Token`: Gitea personal access token (or `Username`/`Password` for bootstrap `EnsureAdminToken`)
- `CACertFile` / `CAPEM`: mounted `aiops-root-ca-pub` certificate (e.g., `/etc/ssl/aiops/ca.crt`)

## Quickstart & Tests

```bash
make -C pkg/gitea-adapter help
GOWORK=off make -C pkg/gitea-adapter build test lint
GOWORK=off make -C pkg/gitea-adapter clean
```
