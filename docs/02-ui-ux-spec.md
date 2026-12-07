# Next-Gen Distributed AIOps Platform — UI/UX & Frontend Specification

**Document ID:** `02-ui-ux-spec.md`  
**Owner Component:** `services/ui-dashboard` (`cmd/ui/main.go` + `web/`)  
**Target Audience:** Human UI/UX Designers & Frontend/Go Coding Agents  
**Status:** Planning Specification (Strictly Documentation — No Application Code)  
**Companion Specifications:** [01-research-and-blockers.md](./01-research-and-blockers.md) · [03-execution-plan.md](./03-execution-plan.md) · [README.md](./README.md)

---

## 1. Executive Summary & Non-Negotiable UI/Security Invariants

`services/ui-dashboard` is the stateless, Dark Mode operational console (`HPA 2..10`, `https://ui.<AIOPS_BASE_DOMAIN>`) for the Next-Gen Distributed AIOps Platform. It serves human operators across four personas (**Platform Engineer**, **Application Developer**, **SRE / On-Call Operator**, and **Engineering Lead / Auditor**) while upholding strict architectural boundaries:

| # | Hard Invariant | UI / Frontend Enforcement Requirement |
| :--- | :--- | :--- |
| **1** | **Zero K8s RBAC & Zero Direct Backend Credentials** | `services/ui-dashboard` holds **zero** Kubernetes RBAC, **zero** direct database/Gitea/LLM credentials. All read state hydrates from **NATS JetStream KV** + filtered **SSE**. All mutations reverse-proxy via `/api/v1/*` to `services/adk-orchestrator` carrying `Authorization: Bearer <token>` and `X-Operator-ID: <operator>`. |
| **2** | **Never Silent `prod` Mutation** | Dropping a commit onto `prod`, promoting from `/stage`, writing `prod` secrets, running `prod` full teardown, or triggering `prod` live-ops prompts **NEVER** executes directly on drop/click. Every `prod` mutation opens a native modal `<dialog>` (`showModal()`) displaying Cosign verification, Trivy `CRITICAL == 0`, Change Risk Score (`0–100`), DB migration rollback lock status, optimistic `resourceVersion`, `15m` TTL countdown, and explicit authenticated HITL confirmation. |
| **3** | **3-Layer `prod` Exclusion for Chaos & Telepresence** | Telepresence intercept panels/copy commands and Chaos fault-injection controls render **ONLY** on `/dev` and `/stage`. On `/prod`, these components MUST NOT be mounted in the DOM at all (not merely hidden via CSS or disabled), reinforcing backend API `403`, unmounted `/chaos/*` routes, `prod` `NetworkPolicy`, and `inject-traffic-agent: disabled`. |
| **4** | **Blank & Detached Repo False-Alarm Suppression** | Repos in `state="blank"` or `state="detached"` display SLO, Synthetic Prober, and GitOps Drift gauges as **`Paused / N/A`** in neutral slate — NEVER red/critical alarms. Blank repos present direct `"Open in VS Code"` and `"Prompt to Scaffold"` empty-state CTAs. |
| **5** | **Write-Only App Secrets Boundary** | UI **NEVER** displays, fetches, caches in `localStorage`, or logs plaintext secret values. Secret tables render **only** Key Name, truncated SHA-256 value fingerprint (`sha256:9f84c2…`), updated timestamp, and operator ID. Inputs use `type="password"` with `autocomplete="off"` and clear component state immediately on `200`/`202`. Pending `prod` HITL secret writes stage values strictly in an unmounted K8s Secret (`app-secrets-<repo>-pending-<approval_id>`, 15m TTL GC), storing ONLY key names + `sha256_prefix` in DB/KV `PendingApproval`. |
| **6** | **Independent Dead-Man's Switch (>30s / 3 Missed Beats)** | `adk-orchestrator` writes `aiops_health/adk-orchestrator` every `10s` (`60s` KV TTL). `ui-dashboard` independently checks it every `5s`; if stale `> 30s` (3 missed beats) or NATS is unreachable, the UI renders an immediate full-width `role="alert"` crimson banner and switches mutating controls to read-only degraded mode while continuing to display last-known KV state. |
| **7** | **Configurable Base Domain (`AIOPS_BASE_DOMAIN`)** | Zero hardcoded `demo.test` strings in frontend bundles. All URLs, iframe origins, and CSP headers derive dynamically at runtime from `AIOPS_BASE_DOMAIN` (default `demo.test`) via `GET /api/v1/ui-config`. |
| **8** | **WCAG 2.1 AA + Modern Native Web Platform** | Native `<dialog>` (`showModal()`), Popover API, `:focus-visible` outlines (`>= 3:1`), `4.5:1` minimum text contrast, never color-alone status indicators, full keyboard parity for Drag-and-Drop, centralized ARIA live regions, and Sanitizer API (`setHTML()`) + CSP nonce/hash XSS protection. |

---

## 2. Information Architecture, Sitemap & Configurable Base Domain

### 2.1 Complete Sitemap (All 11 Routes)

```mermaid
flowchart LR
    Shell["Global Shell\n(Top Bar · Left Nav Rail · Cmd+K · Prompt-to-Change Bar · Dead-Man's Switch)"]

    Home["/ \nOverview, Self-Health,\nPolyglot A2A Graph & Repo Manager"]
    Pipe["/repos/{owner}/{repo}/pipeline\nVisual Drag-and-Drop PR & Commit Board\n+ A2A Sync Train Banner"]
    Dev["/dev\nDev Console (LM Studio Qwen 4)\nSLO · Canary · Drift · Secrets · FinOps\n+ Telepresence + Chaos"]
    Stage["/stage\nStage Console (Google Gemini)\nSLO · Canary · Drift · Secrets · FinOps\n+ Telepresence + Chaos + Promote to Prod"]
    Prod["/prod\nProd Console (Google Gemini)\nSLO · Canary · Drift · HITL Secrets · FinOps\n+ Authenticated HITL Queue (NO Chaos/Telepresence)"]
    Logs["/repos/{owner}/{repo}/logs\nIsolated Per-Repo Log Console\n+ ADK RCA + Polyglot Profiler + Monaco Diff"]
    Code["/code\nEmbedded Dark Mode\nopenvscode-server + workspace-sync"]
    Grafana["/grafana\nEmbedded Dark Mode Grafana OSS\n(4 GitOps-Provisioned Dashboards)"]
    Inc["/incidents\nCausal Dependency Graph,\nEpisodic Memory & Human RCA Feedback"]
    Rep["/reports\nDeterministic Executive Reports\n(DORA · SLO · Security · FinOps · Postmortem · AI Eval)"]
    Eval["/evals\nAI Eval Scoreboard\n(LM Studio Qwen 4 vs. Google Gemini)"]

    Shell --> Home & Dev & Stage & Prod & Code & Grafana & Inc & Rep & Eval
    Home -->|"Repo Card -> Board / Logs / IDE"| Pipe & Logs & Code
    Dev & Stage & Prod -->|"Service Card -> Board / Logs / IDE"| Pipe & Logs & Code
    Pipe -->|"Inspect Logs / Open Branch / Loki"| Logs & Code & Grafana
    Logs -->|"Open in Grafana Loki / Open Branch"| Grafana & Code
    Inc -->|"View Postmortem / Inspect Repo Logs"| Rep & Logs
    Eval -->|"Inspect Ground-Truth Incident"| Inc
```

| Route | Page Title (`<title>`) | Primary Persona(s) | Hydration Source | Interactive Modals / Drawers |
| :--- | :--- | :--- | :--- | :--- |
| `/` | `Overview — AIOps Console` | All Personas | KV (`aiops_health`, `aiops_repos`, `aiops_sync_trains`, `aiops_deployments`, `aiops_leases`) + `GET /api/v1/topology` + SSE | Create Blank Repo, Add Existing Repo, Remove Repo, Prompt-to-Change Drawer |
| `/repos/{owner}/{repo}/pipeline` | `{owner}/{repo} Pipeline — AIOps Console` | Developer, SRE | `GET /api/v1/repos/{o}/{r}/pipeline` + `GET .../commits/{sha}/preflight` + KV (`aiops_sync_trains`, `aiops_canaries`, `aiops_approvals`, `aiops_leases`) + SSE | Preview & Merge Drawer (Monaco), Promotion/Rollback HITL Drawer, Close PR Confirm, Revert/Cherry-Pick/Tag Modal |
| `/dev` | `Dev Environment — AIOps Console` | Developer, SRE | KV (`aiops_repos`, `aiops_deployments`, `aiops_canaries`, `aiops_drift`, `aiops_intercepts`) + SSE | Write-Only Secrets/Config, Telepresence Command Popover, Chaos Injection Modal, Drift Diff Modal |
| `/stage` | `Stage Environment — AIOps Console` | Developer, SRE | Same as `/dev` | Same as `/dev` + **Promote `<sha>` to Prod** Confirmation Drawer |
| `/prod` | `Prod Environment — AIOps Console` | SRE, Platform Eng | KV (`aiops_repos`, `aiops_deployments`, `aiops_canaries`, `aiops_drift`, `aiops_approvals`) + SSE | Write-Only Secrets/Config (HITL-queued), HITL Approval Review Drawer, Drift Diff Modal (**NO Chaos / NO Telepresence**) |
| `/repos/{owner}/{repo}/logs` | `{owner}/{repo} Logs — AIOps Console` | Developer, SRE | Bounded 200-line REST tail + filtered SSE (`AIOPS_LOGS`) + Incident/Profiler/Diff REST | Jump to Crash (`Previous: true`), Capture 5s Profiler Snapshot, Ask ADK Drawer |
| `/code` | `VS Code Workspace — AIOps Console` | Developer | Embedded iframe (`https://code.<domain>`) + `aiops_workspace_sync` KV | Workspace Folder Picker, Untrusted TLS CA Help Callout |
| `/grafana` | `Grafana Observability — AIOps Console` | SRE, Platform Eng | Embedded iframe (`https://grafana.<domain>`) + 4 Dashboard Tabs | Dashboard Env/Repo Filter Toolbar, Untrusted TLS CA Help Callout |
| `/incidents` | `Incidents & Causal RCA — AIOps Console` | SRE, Developer | `GET /api/v1/incidents` + KV (`aiops_incidents`) + SSE | Human RCA Feedback (`Accurate` / `Wrong RCA + Correction Note`), Causal Subgraph Table View |
| `/reports` | `Executive Reports — AIOps Console` | Lead, Auditor, Platform Eng | `GET /api/v1/reports/{dora,slo,security,finops,ai-eval,postmortems,postmortem/:id}` | Markdown/JSON Download Exporter, Postmortem Detail Reader |
| `/evals` | `AI Eval Scoreboard — AIOps Console` | SRE, AI/Platform Eng | `GET /api/v1/evals` + SSE (`eval.completed`) | Eval Run Detail & Prompt Template Diff Drawer |

---

### 2.2 Configurable Base Domain Rendering (`AIOPS_BASE_DOMAIN`)

`services/ui-dashboard` reads `AIOPS_BASE_DOMAIN` from its container environment (default: `demo.test`, matching `cmd/bootstrap --domain=<domain>`) and exposes it via `GET /api/v1/ui-config` AND an inline JSON bootstrap tag `<script id="aiops-config" type="application/json">` rendered server-side in `index.html`.

**URL Resolution Contract (Zero Hardcoded Domains):**

| Surface | Dynamic URL Pattern | Example (`AIOPS_BASE_DOMAIN=demo.test`) | Rendered Where |
| :--- | :--- | :--- | :--- |
| **AIOps Dark Mode UI** | `https://ui.<domain>` | `https://ui.demo.test` | Origin, canonical links, CSP `frame-ancestors` |
| **Gitea & OCI Registry** | `https://gitea.<domain>/<owner>/<repo>` | `https://gitea.demo.test/admin/go-gateway-svc` | Repo cards, PR/Commit external links, SBOM links |
| **Dark Mode Web IDE** | `https://code.<domain>/?folder=/home/workspace/<owner>/<repo>` | `https://code.demo.test/?folder=/home/workspace/admin/node-orders-svc` | `/code` iframe + `"Open in VS Code"` links |
| **Grafana OSS (4 Dashboards)** | `https://grafana.<domain>/d/<uid>?theme=dark&kiosk=tv&var-env=<env>&var-repo=<repo>` | `https://grafana.demo.test/d/aiops-rollout-progress?theme=dark&kiosk=tv` | `/grafana` iframe tabs |
| **Grafana Loki Deep-Link** | `https://grafana.<domain>/explore?theme=dark&schemaVersion=1&panes=...` (LogQL `{env="<env>",owner="<owner>",repo="<repo>",pod=~"<pod>"}`) | `https://grafana.demo.test/explore?...` | `"Open in Grafana Loki"` button on `/logs` |
| **Infinite-Repo Env Path Ingress** | `https://{dev\|stage\|prod}.<domain>/<repo>/` | `https://dev.demo.test/go-gateway-svc/` | Repo cards on `/`, `/dev`, `/stage`, `/prod`, `/pipeline` |
| **Read-Only SRE MCP Server** | `https://ui.<domain>/mcp` | `https://ui.demo.test/mcp` | `/reports` & `Cmd+K` `"Copy MCP Endpoint"` |

> [!IMPORTANT]
> Infinite-repo path routing (`https://{dev,stage,prod}.<domain>/<repo>/`) guarantees that onboarding Repo `#2..#N` requires **zero `/etc/hosts` edits** and **zero TLS certificate regeneration**. The UI MUST always construct service links with the trailing `/<repo>/` path prefix (never `<repo>.dev.<domain>`).

### 2.3 Cross-Origin Iframe & Dynamic CSP Header Matrix

Per Modern Web Security guidelines, every surface emits strict headers dynamically interpolated with `AIOPS_BASE_DOMAIN`:

| Origin | `Content-Security-Policy` Directives | Companion Security Headers |
| :--- | :--- | :--- |
| **`https://ui.<domain>`** (`services/ui-dashboard`) | `default-src 'self'; script-src 'nonce-{RANDOM}' 'strict-dynamic' 'report-sample'; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; frame-src https://code.<domain> https://grafana.<domain>; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none';` | `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: strict-origin-when-cross-origin`, `Cross-Origin-Opener-Policy: same-origin-allow-popups`, `Cross-Origin-Resource-Policy: same-origin`, `Permissions-Policy: camera=(), geolocation=(), microphone=()` |
| **`https://code.<domain>`** (`openvscode-server`) | `frame-ancestors 'self' https://ui.<domain>;` | **Omit `X-Frame-Options`** (setting `DENY`/`SAMEORIGIN` breaks cross-subdomain framing in clients without `frame-ancestors` precedence). |
| **`https://grafana.<domain>`** (`Grafana OSS`) | `frame-ancestors 'self' https://ui.<domain>;` (`GF_SECURITY_ALLOW_EMBEDDING=true`, `GF_USERS_DEFAULT_THEME=dark`, `GF_USERS_ALLOW_SIGN_UP=false`, `GF_SECURITY_COOKIE_SAMESITE=none`, `GF_SECURITY_COOKIE_SECURE=true`) | **Omit `X-Frame-Options`**. Uses `SameSite=None; Secure; Partitioned` cookies where supported so embedded sessions work cleanly across `ui.<domain>` and `grafana.<domain>`. |

> [!NOTE]
> **Monaco Editor Asset Hosting**: Monaco (`vs-dark`) workers and stylesheets MUST be self-hosted inside `services/ui-dashboard/web/assets/monaco/` (zero external CDN requests) so `script-src 'nonce-...' 'strict-dynamic'` and air-gapped/local cluster usage work reliably with zero external network dependencies.

---

## 3. Dark Mode Design System & WCAG 2.1 AA Tokens

### 3.1 Native Dark Mode Foundation & FOUC Prevention

`services/ui-dashboard` is a **Dark-First Ops Console** engineered for long SRE/developer shifts with minimal eye strain and zero white initial-paint flash:

```html
<!-- Placed first inside <head> before stylesheets to prevent light-canvas FOUC -->
<meta name="color-scheme" content="dark">
```

```css
/* Top-level unscoped :root tokens */
:root {
  /* Native browser UI (scrollbars, form controls, default canvas) locked to dark */
  color-scheme: dark;
  accent-color: var(--accent-primary);

  /* ===== 1. Slate / Zinc Surface Ladder ===== */
  --bg-canvas: #09090b;          /* App background (Zinc 950) */
  --bg-surface-1: #111318;       /* Primary cards, nav rail, top bar */
  --bg-surface-2: #1b2029;       /* Nested panels, swimlanes, table headers, inputs */
  --bg-surface-3: #262d3a;       /* Hover states, elevated popovers, active row */
  --bg-code: #0d1117;            /* Log console, Monaco frame, CLI command blocks */
  --bg-backdrop: rgb(2 6 23 / 0.74);

  /* ===== 2. Borders & Component Boundaries (WCAG 1.4.11 >= 3:1) ===== */
  --border-subtle: #262e3d;      /* Decorative dividers & card hairlines ONLY */
  --border-control: #64748b;     /* Inputs, checkboxes, secondary buttons (>= 3.43:1 on surface-2) */
  --border-strong: #94a3b8;      /* Hover control border & active card framing (>= 5.39:1 on surface-3) */
  --focus-ring: #38bdf8;         /* :focus-visible outline (>= 6.45:1 across all surfaces) */

  /* ===== 3. Typography Colors (WCAG 1.4.3 >= 4.5:1) ===== */
  --text-primary: #f8fafc;       /* Headings, values, primary labels (>= 13.21:1) */
  --text-secondary: #cbd5e1;     /* Body copy, table cells, metadata (>= 9.31:1) */
  --text-muted: #94a3b8;         /* Timestamps, helper captions (>= 5.39:1 on surface-3) */
  --text-on-primary: #082f49;    /* Text inside primary Sky CTA button (6.48:1) */
  --text-on-danger: #fef2f2;     /* Text inside destructive Crimson CTA button (5.91:1) */
  --text-on-success: #052e16;    /* Text inside Approve/Merge Emerald button (7.75:1) */

  /* ===== 4. Primary Action Accents ===== */
  --accent-primary: #38bdf8;
  --accent-primary-hover: #7dd3fc;
  --accent-danger-bg: #b91c1c;
  --accent-danger-hover: #dc2626;
  --accent-success-bg: #34d399;
  --accent-success-hover: #6ee7b7;

  /* ===== 5. Semantic Status & Environment Tokens ===== */
  /* DEV Environment (Sky Blue) */
  --status-dev-fg: #7dd3fc;
  --status-dev-bg: #0c2538;
  --status-dev-border: #38bdf8;

  /* STAGE Environment (Amber Gold) */
  --status-stage-fg: #fcd34d;
  --status-stage-bg: #2d2108;
  --status-stage-border: #f59e0b;

  /* PROD Environment (Violet — intentionally distinct from red critical alerts!) */
  --status-prod-fg: #d8b4fe;
  --status-prod-bg: #25143a;
  --status-prod-border: #a855f7;

  /* HEALTHY / ACTIVE / PASS / VALID DROP (Emerald) */
  --status-healthy-fg: #6ee7b7;
  --status-healthy-bg: #06281e;
  --status-healthy-border: #10b981;

  /* CANARY / ROLLING / A2A SYNCING (Cyan) */
  --status-canary-fg: #67e8f9;
  --status-canary-bg: #082834;
  --status-canary-border: #06b6d4;

  /* DRIFT / WARNING / DEGRADED (Orange) */
  --status-drift-fg: #fdba74;
  --status-drift-bg: #2e1908;
  --status-drift-border: #f97316;

  /* CRITICAL / ERROR / BLOCKED / DEAD-MAN'S SWITCH (Crimson Red) */
  --status-critical-fg: #fca5a5;
  --status-critical-bg: #351015;
  --status-critical-border: #ef4444;

  /* INTERCEPTED — Telepresence Local Debug (Fuchsia/Magenta, non-prod only) */
  --status-intercepted-fg: #f0abfc;
  --status-intercepted-bg: #2d1035;
  --status-intercepted-border: #d946ef;

  /* BLANK / DETACHED / PAUSED (Neutral Slate — zero alarm tone) */
  --status-neutral-fg: #cbd5e1;
  --status-neutral-bg: #1e293b;
  --status-neutral-border: #64748b;

  /* ===== 6. Typography Scale (rem-based, respects OS text scale) ===== */
  --font-sans: "Inter", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
  --font-mono: "JetBrains Mono", ui-monospace, "SFMono-Regular", Menlo, Consolas, monospace;

  --text-xs: 0.75rem;      /* 12px — badges, table labels, timestamps */
  --text-sm: 0.875rem;     /* 14px — default UI body, controls, log lines */
  --text-base: 1rem;       /* 16px — primary descriptions, modal copy */
  --text-lg: 1.125rem;     /* 18px — card & drawer headings */
  --text-xl: 1.375rem;     /* 22px — page H1 title */
  --text-2xl: 1.75rem;     /* 28px — KPI hero numbers (tabular-nums) */

  --leading-tight: 1.25;
  --leading-normal: 1.5;
  --leading-mono: 1.45;

  /* ===== 7. Spacing (4px base grid), Radii & Shell Geometry ===== */
  --space-1: 0.25rem;  /* 4px */
  --space-2: 0.5rem;   /* 8px */
  --space-3: 0.75rem;  /* 12px */
  --space-4: 1rem;     /* 16px */
  --space-5: 1.25rem;  /* 20px */
  --space-6: 1.5rem;   /* 24px */
  --space-8: 2rem;     /* 32px */

  --radius-sm: 4px;
  --radius-md: 8px;
  --radius-lg: 12px;
  --radius-pill: 9999px;

  --topbar-height: 56px;
  --navrail-width: 224px;
  --navrail-collapsed-width: 64px;
  --promptbar-height: 52px;

  /* ===== 8. Native Scrollbar Tokens (DO NOT transition scrollbar-color — WebKit bug 311752) ===== */
  --scrollbar-thumb: #475569;
  --scrollbar-track: #111318;
  scrollbar-color: var(--scrollbar-thumb) var(--scrollbar-track);
}
```

> [!CAUTION]
> **Color Mixing Rule for Frontend Agents**: Never generate dynamic tints with `color-mix(in oklch, ...)` when mixing with white/black/grays (Chromium bug `565837690` resolves low-chroma `oklch` powerless hue to magenta-red). Always use the predefined `--status-*-bg` tokens above or `color-mix(in oklab, ...)` if runtime mixing is unavoidable.

### 3.2 Mathematically Verified WCAG 2.1 AA Contrast Matrix

Every foreground/background and interactive border pair is verified against WCAG 2.1 AA (`>= 4.5:1` normal text, `>= 3.0:1` UI boundaries/icons):

| Token Pair | Foreground | Background | Verified Ratio | WCAG 2.1 Result |
| :--- | :--- | :--- | :---: | :---: |
| `--text-primary` on `--bg-canvas` / `--bg-surface-3` | `#f8fafc` | `#09090b` / `#262d3a` | `19.02:1` / `13.21:1` | Pass (AAA) |
| `--text-secondary` on `--bg-surface-1` / `--bg-surface-3` | `#cbd5e1` | `#111318` / `#262d3a` | `12.52:1` / `9.31:1` | Pass (AAA) |
| `--text-muted` on `--bg-surface-1` / `--bg-surface-3` | `#94a3b8` | `#111318` / `#262d3a` | `7.25:1` / `5.39:1` | Pass (AA+) |
| `--focus-ring` on `--bg-surface-1` / `--bg-surface-3` | `#38bdf8` | `#111318` / `#262d3a` | `8.67:1` / `6.45:1` | Pass (1.4.11) |
| `--border-control` on `--bg-surface-1` / `--bg-surface-2` | `#64748b` | `#111318` / `#1b2029` | `3.90:1` / `3.43:1` | Pass (1.4.11) |
| Primary CTA (`--text-on-primary` on `--accent-primary`) | `#082f49` | `#38bdf8` | `6.48:1` | Pass (AA+) |
| Danger CTA (`--text-on-danger` on `--accent-danger-bg`) | `#fef2f2` | `#b91c1c` | `5.91:1` | Pass (AA+) |
| Approve/Merge CTA (`--text-on-success` on `--accent-success-bg`) | `#052e16` | `#34d399` | `7.75:1` | Pass (AAA) |
| `dev` badge (`--status-dev-fg` on `--status-dev-bg`) | `#7dd3fc` | `#0c2538` | `9.42:1` | Pass (AAA) |
| `stage` badge (`--status-stage-fg` on `--status-stage-bg`) | `#fcd34d` | `#2d2108` | `10.93:1` | Pass (AAA) |
| `prod` badge (`--status-prod-fg` on `--status-prod-bg`) | `#d8b4fe` | `#25143a` | `9.58:1` | Pass (AAA) |
| `healthy` badge (`--status-healthy-fg` on `--status-healthy-bg`) | `#6ee7b7` | `#06281e` | `10.36:1` | Pass (AAA) |
| `canary` badge (`--status-canary-fg` on `--status-canary-bg`) | `#67e8f9` | `#082834` | `10.63:1` | Pass (AAA) |
| `drift` badge (`--status-drift-fg` on `--status-drift-bg`) | `#fdba74` | `#2e1908` | `9.89:1` | Pass (AAA) |
| `critical` badge (`--status-critical-fg` on `--status-critical-bg`) | `#fca5a5` | `#351015` | `8.95:1` | Pass (AAA) |
| `intercepted` badge (`--status-intercepted-fg` on `--status-intercepted-bg`) | `#f0abfc` | `#2d1035` | `9.65:1` | Pass (AAA) |
| `blank` / `detached` badge (`--status-neutral-fg` on `--status-neutral-bg`) | `#cbd5e1` | `#1e293b` | `9.85:1` | Pass (AAA) |

### 3.3 Non-Color Redundancy Matrix (WCAG 1.4.1 Use of Color)

Color is **never** the sole carrier of status. Every status pill combines **Color + Distinct Geometric Icon + Text Label**:

| Semantic State | Visual Icon (`aria-hidden="true"`) | Badge Text Format | Border Style |
| :--- | :--- | :--- | :--- |
| `healthy` / `active` | Filled checkmark circle (`✓`) | `Healthy` / `Active` | Solid 1px `--status-healthy-border` |
| `canary` / `rolling` | Half-filled split circle (`◐`) | `Canary 50%` | Dashed 1px `--status-canary-border` |
| `drift` / `degraded` | Triangle exclamation (`▲`) | `Drift` / `Degraded` | Solid 1px `--status-drift-border` |
| `critical` / `blocked` | Octagon cross (`✕`) | `Critical` / `Blocked` | Solid 2px `--status-critical-border` |
| `intercepted` (non-prod only) | Routing fork arrow (`⇄`) | `Intercepted → Local` | Dashed 1px `--status-intercepted-border` |
| `blank` / `detached` | Hollow circle (`○`) / Unlink (`⊘`) | `Blank (Paused)` / `Detached` | Dotted 1px `--status-neutral-border` |
| `hitl-pending` (`prod`) | Shield lock (`🛡`) | `HITL Approval (14:20)` | Solid 2px `--status-prod-border` |

### 3.4 Focus Rings, Forced Colors Mode, Reduced Motion & Scrollbars

```css
/* High-contrast keyboard focus ring (never suppress outline without replacement) */
:where(a:any-link, button, input, select, textarea, [tabindex]):focus-visible {
  outline: 2px solid var(--focus-ring);
  outline-offset: 2px;
}

/* Numeric tabular alignment for SHAs, latencies, error budgets, costs, countdowns */
.tabular-nums {
  font-variant-numeric: tabular-nums;
}

/* Windows High Contrast / Forced Colors Mode support */
@media (forced-colors: active) {
  :where(a:any-link, button, input, select, textarea, [tabindex]):focus-visible {
    outline: 3px solid Highlight;
    outline-offset: 2px;
  }
  .status-badge, .card, .drop-zone {
    border: 1px solid CanvasText;
    box-shadow: none;
  }
}

/* Legacy WebKit scrollbar fallback gated cleanly via @supports */
@supports not (scrollbar-color: auto) {
  .scroller { scrollbar-width: auto; }
  .scroller::-webkit-scrollbar { width: 10px; height: 10px; }
  .scroller::-webkit-scrollbar-thumb { background: var(--scrollbar-thumb); border-radius: 5px; }
  .scroller::-webkit-scrollbar-track { background: var(--scrollbar-track); }
}
```

---

## 4. Global Application Shell, `Cmd+K` Palette & Prompt-to-Change Bar

### 4.1 Persistent Application Shell Wireframe

```text
+---------------------------------------------------------------------------------------------------+
| [Skip to main content (sr-only, visible on focus)]                                                |
| [==] AIOps Console  |  Domain: demo.test [HA]  |  [DEV:4] [STAGE:4] [PROD:4 (1 HITL)]             |
|                     |  [ Search / Jump... (Cmd+K) ]  |  (o) SSE Live  |  Op: jay [Bearer OK]      |
+---------------------+-----------------------------------------------------------------------------+
| [DEAD-MAN'S SWITCH BANNER — hidden when healthy; full-width crimson role="alert" when stale >30s] |
+---------------------+-----------------------------------------------------------------------------+
| LEFT NAV RAIL       | <main id="main-content">                                                    |
|                     |   <h1 tabindex="-1">Page Heading</h1>                                       |
|  CORE               |                                                                             |
|   [*] Overview   /  |   [ Route-specific workspace content ... ]                                  |
|   [ ] Incidents /i  |                                                                             |
|   [ ] Reports   /r  |                                                                             |
|   [ ] AI Evals  /e  |                                                                             |
|                     |                                                                             |
|  ENVIRONMENTS       |                                                                             |
|   [D] Dev      /dev |                                                                             |
|   [S] Stage  /stage |                                                                             |
|   [P] Prod    /prod |                                                                             |
|                     |                                                                             |
|  WORKBENCH          |                                                                             |
|   [>] VS Code /code |                                                                             |
|   [~] Grafana /graf |                                                                             |
|                     |                                                                             |
|  REPOS (4)          |                                                                             |
|   - go-gateway-svc  |                                                                             |
|     [Board] [Logs]  |                                                                             |
|   - node-orders-svc |                                                                             |
|     [Board] [Logs]  |                                                                             |
|   - java-inv-svc    |                                                                             |
|     [Board] [Logs]  |                                                                             |
|   - python-ml-risk  |                                                                             |
|     [Board] [Logs]  |                                                                             |
+---------------------+-----------------------------------------------------------------------------+
| [AI Prompt] Scope: [All Repos v] Env: [dev v] | "Fix 500 in python-ml-risk-svc or scale stage..." |
|                                               | Mode Preview: [Auto-Detect]      [Run Prompt ->]  |
+---------------------------------------------------------------------------------------------------+
```

**Responsive Shell Behavior:**
- **Desktop (`>= 1024px`)**: Persistent `224px` Left Nav Rail (collapsible to `64px` icon rail).
- **Tablet / Narrow (`< 1024px`)**: Left Nav Rail converts to a native swipeable slide-in drawer (`popover="manual"` + `role="dialog"` + `main.inert = true` while open, removing `role` when rendered as persistent sidebar per Modern Web Guidance).
- **Operator Auth Control & BFF Session (`Op: jay [Session OK]`)**: Clicking opens a `<dialog>` session drawer where the operator submits `X-Operator-ID` and the Bearer token to `POST /api/v1/auth/session`. `services/ui-dashboard` validates the token against `adk-orchestrator` and sets a hardened `HttpOnly; Secure; SameSite=Lax; Path=/` `__Host-aiops_session` cookie (never stored in `localStorage` or URL query strings!). This allows native browser `EventSource` (`/api/v1/events/stream`) to authenticate automatically without custom headers, while `ui-dashboard` BFF translates the session cookie into upstream `Authorization: Bearer <token>` and `X-Operator-ID: <operator>` headers on every reverse-proxied `/api/v1/*` request to `adk-orchestrator`. Logging out calls `DELETE /api/v1/auth/session`, returning `Clear-Site-Data: "cookies", "storage", "cache"`.

### 4.2 `Cmd+K` Command Palette Specification

Implemented as a native modal `<dialog id="cmd-palette" closedby="any" aria-labelledby="cmd-title">` opened via `showModal()` on `Meta+K` (macOS) / `Ctrl+K` (Linux/Windows) or Top Bar trigger button.

```text
+-----------------------------------------------------------------------+
| [Q] Type a command, repo, route, or incident ID...             [Esc]  |
+-----------------------------------------------------------------------+
| NAVIGATE                                                              |
|  > Go to /prod — Production Console (1 pending HITL)          [g p]   |
|    Go to /repos/admin/java-inventory-svc/pipeline             [Board] |
|    Go to /repos/admin/python-ml-risk-svc/logs                 [Logs]  |
|    Go to /grafana — Network & East-West Traffic Monitor       [g g]   |
| ACTIONS                                                               |
|    + Create Blank Repo (blank_minimal / blank_empty)                  |
|    + Add Existing Gitea Repo                                          |
|    Copy Telepresence Intercept Command (dev/stage ONLY)               |
|    Copy Read-Only SRE MCP URL (https://ui.<domain>/mcp)               |
|    Export DORA Report (Markdown)                                      |
| ACTIVE INCIDENTS & TRAINS                                             |
|    [INC-402] Root: python-ml-risk-svc (3 collapsed alerts)            |
|    [TRAIN-18] java-inventory-svc OpenAPI break (3 linked PRs)         |
+-----------------------------------------------------------------------+
| [Up/Down] Select   [Enter] Run   [Esc] Close                          |
+-----------------------------------------------------------------------+
```

- **Accessibility**: Search `<input role="combobox" aria-expanded="true" aria-controls="cmd-results" aria-activedescendant="...">` paired with `<ul id="cmd-results" role="listbox">`.
- **Guardrail**: Non-prod commands (`Copy Telepresence Intercept`, `Inject Chaos`) explicitly annotate `(dev / stage only)` and never list `prod` as a target.

### 4.3 Global Prompt-to-Change Bar & Execution Drawer

Pinned along the bottom of the shell (shortcut `/` when outside text inputs; toggleable to compact pill so it never obscures dense tables or `/code` / `/grafana` iframes).

- **Inputs**:
  1. **Repo Scope `<select>`**: `All Managed Repos` or specific `owner/repo` (auto-defaults to current repo when viewing `/pipeline` or `/logs`).
  2. **Environment `<select>`**: `dev` (LM Studio `Qwen 4`), `stage` (Gemini), `prod` (Gemini · HITL Required).
  3. **Prompt `<input>`**: Free-form natural language instruction (e.g., `"Fix 500 error in python-ml-risk-svc"`, `"Scaffold FastAPI service with /readyz for blank-svc"`, `"Scale node-orders-svc in stage to 3 replicas"`).
- **Dual-Mode Execution Drawer (`<dialog>` opened with `showModal()` on submit)**:
  - Streams ADK Intent Router classification over SSE (`event: prompt.step`):
    - **Path A — Code / Config / Manifest Intent**: Shows `Mode: Pure-API Code-Change Agent (RepoPROpener ONLY · Zero shell exec · Zero K8s RBAC)`, live step counter (`Tool Calls: 3/8 · Turns: 2/6`), created branch `aiops/prompt-<id>`, live inline **`vs-dark` Monaco diff**, and action buttons: **`Open in Pipeline Board`**, **`Edit in VS Code (/code)`**, and **`View PR in Gitea`**.
    - **Path B — Live Cluster Ops Intent**: Shows `Mode: Live Ops Planner + Deterministic Policy Gate`:
      - On `dev`/`stage` (passing policy & non-migration): Acquires per-`(env, owner, repo)` deploy lease → executes via `ClusterMutator` → streams rollout verification.
      - On `prod` (OR high-impact OR DB migration): Persists HITL Pending Approval (`15m` TTL + `resourceVersion`), emits Generic Webhook alert, and renders the **Authenticated HITL Approval Form** directly inside the drawer.

---

## 5. Complete Screen-by-Screen Wireframes & Component Specifications

### 5.1 `/` — Overview, Self-Health, Polyglot A2A Graph & Repo Manager

#### Wireframe Layout
```text
+===================================================================================================+
| [!] CONTROL PLANE UNREACHABLE (Only visible when aiops_health/adk-orchestrator stale > 30s)       |
|     adk-orchestrator heartbeat expired 42s ago (last seen 20:14:02Z). Mutations paused; read-only |
|     JetStream KV view active.  [Retry Check (in 4s)]  [View Self-Health Runbook]                  |
+===================================================================================================+

OVERVIEW & CONTROL PLANE SELF-HEALTH                                      Profile: [HA] | Domain: demo.test
+---------------------------------------------------------------------------------------------------+
| PLATFORM SELF-HEALTH STRIP (Horizontal wrap strip; clickable pills link to /grafana or runbooks)  |
| [✓] Orchestrator 2/2 HPA | [✓] A2A Sync 2/2 | [✓] Incident Eng 3/20 (lag:0) | [✓] NATS Raft 3/3   |
| [✓] Postgres+pgvector HA | [✓] Gitea+Kaniko | [✓] VM+Loki+Jaeger+Grafana    | [✓] TLS CA (312d)   |
| [✓] Backup Freshness: 2h ago (OK)           | [◐] Active Sync Trains: 1     | [🛡] Prod HITL: 1    |
+---------------------------------------------------------------------------------------------------+

POLYGLOT A2A DEPENDENCY & TRAFFIC GRAPH (Env: [dev*] [stage] [prod])      [Graph View*] [Table View]
+---------------------------------------------------------------------------------------------------+
|   +------------------+                                                                            |
|   | Traefik Gateway  |  https://dev.<domain>/<repo>/                                              |
|   +--------+---------+                                                                            |
|            | 42 RPS · p99 18ms · 0.0% 5xx                                                         |
|            v                                                                                      |
|   +------------------------+  t=2500ms (OK)   +-------------------------+  t=800ms (OK)           |
|   | go-gateway-svc   [Go]  +----------------->| node-orders-svc [Node]  +------------------+      |
|   | sha:a1b2c3d · ✓ Active |                  | sha:d4e5f6a · ◐ Train#18|                  |      |
|   | CV: 0 | NetPol: ✓      +--------+         | CV: 0 | NetPol: ✓       |                  |      |
|   +------------------------+        |         +------------+------------+                  |      |
|                                     | t=1200ms (OK)        | t=900ms (OK)                  v      |
|                                     v                      v                  +------------------+ |
|                          +-------------------------+ <-----+                  | python-ml-risk   | |
|                          | java-inventory-svc [Jv] |                          | [Python/FastAPI] | |
|                          | sha:9876abc · ◐ Train#18|                          | sha:7788ef0 · ✓  | |
|                          | CV: 1 drift | NetPol: ✓ |                          | CV: 0 | NetPol:✓ | |
|                          +-------------------------+                          +------------------+ |
|  Legend: [✓] Timeout Budget OK  [✕] Retry-Storm Blocked  CV = Runtime Contract Violations         |
|          [◐] Linked A2A Sync Train (#18: Java -> Node -> Go)     [Open Network Graph in Grafana]  |
+---------------------------------------------------------------------------------------------------+

MANAGED REPOSITORIES (5)    [Search repos...]  Filter: [All*] [Active] [Configured] [Blank] [Detached]
                            [+ Add Existing Repo]   [+ Create Blank Repo]
+-----------------------------------------------+ +-------------------------------------------------+
| go-gateway-svc (admin)        [Go] [✓ Active] | | java-inventory-svc (admin)  [Java] [✓ Active]   |
| A2A Train #18 · 1 Open PR · 0 Critical CVEs   | | A2A Train #18 · 1 Open PR · CV Drift: 1 (dev)   |
|  DEV   a1b2c3d  ✓  dev.demo.test/go-gateway.. | |  DEV   9876abc  ✓  dev.demo.test/java-invent..  |
|  STAGE a1b2c3d  ✓  stage.demo.test/go-gate... | |  STAGE 9876abc  ✓  stage.demo.test/java-inv...  |
|  PROD  8f12e01  🛡 prod.demo.test/go-gatew... | |  PROD  5541a90  ✓  prod.demo.test/java-inv...   |
| [Pipeline Board] [Logs] [VS Code] [Secrets] [x]| | [Pipeline Board] [Logs] [VS Code] [Secrets] [x] |
+-----------------------------------------------+ +-------------------------------------------------+
+-----------------------------------------------+
| billing-worker (admin)      [—] [○ Blank]     |
| Blank Repo (blank_minimal) — SLO, Synthetic   |
| Prober & Drift Detection PAUSED (0 alarms).   |
| [Open in VS Code]  [Prompt to Scaffold]  [x]  |
+-----------------------------------------------+
```

#### Component Specifications for `/`
1. **Independent Dead-Man's Switch Banner**:
   - `adk-orchestrator` writes `aiops_health/adk-orchestrator` every **`10s`** (`60s` KV TTL). Driven solely by `ui-dashboard`'s background watcher checking every **`5s`**; alert triggers when age **`> 30s`** (3 consecutive missed beats) or NATS is unreachable.
   - Markup: `<div role="alert" aria-live="assertive" class="deadman-banner">` positioned above `<main>` so it is never hidden inside an `inert` container.
   - Disables all mutating CTAs (`aria-disabled="true"` with tooltip `"Unavailable while adk-orchestrator is unreachable"`), while keeping read-only KV views, `/grafana`, and `/code` accessible.
2. **Polyglot A2A Dependency Graph**:
   - Hydrated via `GET /api/v1/topology?env={env}` (backed by Jaeger `/api/dependencies` + `.aiops.yaml` `depends_on` edges + VictoriaMetrics OTel `spanmetrics` `RPS`/`5xx %`/`p99` + `aiops_contract_violations_total`) and updated live over SSE.
   - Clicking a node opens a quick popover with direct links (`Pipeline Board`, `Logs`, `VS Code`, `Grafana Contract Dashboard`).
   - **Accessible Table View Toggle**: Switches between interactive SVG graph and a semantic `<table>` listing `Upstream -> Downstream`, `Timeout/Retry Budget Formula`, `NetworkPolicy Synthesized`, `RPS`, `p99`, `5xx`, and `Contract Violations` (WCAG 1.1.1).
3. **`+ Create Blank Repo` Modal (`<dialog>` via `showModal()`, `closedby="none"` when dirty)**:
   - Fields:
     - `Owner` (select/text, default configured Gitea org/admin)
     - `Repository Name` (required slug `^[a-z0-9][a-z0-9-]{1,62}$`, live preview of future ingress URL `https://{env}.<domain>/<repo>/`)
     - `Description` (optional)
     - `Initialization Mode` (radio fieldset):
       - **`blank_minimal` (Recommended, default)**: Seeds initial `README.md` on `main` so `openvscode-server` (`workspace-sync`) and Prompt-to-PR work immediately with zero empty-HEAD Git errors.
       - **`blank_empty`**: Creates a completely empty bare Git repository (zero commits).
     - `Optional Starter Pack` (toggle/select): `None (Stay Blank)` | `Go (net/http + OTel)` | `Node 22 (Fastify + TS)` | `Java 21 (Spring Boot 3)` | `Python 3.12 (FastAPI)` — when chosen, opens a starter PR scaffolding `.aiops.yaml`, `openapi.yaml`, `Dockerfile`, CI workflow, and `k8s/{dev,stage,prod}/`.
   - Inline Info Alert: *"New blank repos start in `state="blank"` — SLO alerts, Synthetic Prober, and Drift checks stay paused until first active deploy."*
4. **`+ Add Existing Repo` Modal (`<dialog>` via `showModal()`)**:
   - Queries `GET /api/v1/repos/discover` to list unmanaged Gitea repositories.
   - Selecting a repo previews detected `.aiops.yaml`, `openapi.yaml`, `k8s/{dev,stage,prod}` AST, and CI workflow status.
   - Checkbox (default checked): `Auto-open starter scaffold PR if .aiops.yaml or Kaniko CI workflow is missing` (`auto_scaffold_pr: true`).
5. **`Remove Repo` Modal (`<dialog>` via `showModal()`, `autofocus` on `Cancel` button!)**:
   - Two mutually exclusive radio cards:
     - **Soft Detach (`teardown=false`, Default)**: Removes Gitea HMAC webhook, stops log/metric watchers, sets `state="detached"` in `aiops_repos` KV. **All live K8s workloads remain untouched.**
     - **Full Teardown (`teardown=true`, Destructive)**: Immediately deletes `dev` & `stage` K8s workloads AND **queues an Authenticated HITL Approval (`15m` TTL)** before deleting any `prod` workload. Requires typing `<owner>/<repo>` in a confirmation input to enable the crimson `"Detach & Teardown"` submit button.

---

### 5.2 `/repos/{owner}/{repo}/pipeline` — Visual Drag-and-Drop PR & Commit Release Board

#### Wireframe Layout
```text
BREADCRUMB: Overview / admin / java-inventory-svc / Pipeline Board
HEADER:     admin/java-inventory-svc  [Java 21] [✓ Active]   [Open Logs] [Open VS Code] [Gitea ->]

+===================================================================================================+
| [◐] A2A SYNC TRAIN #18 ACTIVE — Breaking OpenAPI Change Detected in java-inventory-svc            |
| Diff: /reserve response renamed field `stock_qty` -> `available_units` (oasdiff: BREAKING)        |
| Linked PRs: [1. java-inventory-svc PR #14 ✓ CI] -> [2. node-orders-svc PR #29 ✓ CI]               |
|          -> [3. go-gateway-svc PR #11 ✓ CI]   |  Timeout Budget: ✓ All OK  |  CDCT: ✓ 3/3 Pass    |
| Topological Rollout Order: 1. java-inventory-svc -> 2. node-orders-svc -> 3. go-gateway-svc       |
| [!] Independent merge of PR #14 blocked until train merges together.                              |
|                                   [Review Train Diffs]  [Merge & Promote Sync Train (Topological)]|
+===================================================================================================+

KEYBOARD HINT: Focus any card and press [Enter]/[Space] or open [...] menu for non-drag move/actions.

+------------------+  +------------------+  +------------------+  +------------------+  +------------------+
| 1. OPEN PRs (2)  |  | 2. main COMMITS  |  | 3. dev (Qwen 4)  |  | 4. stage (Gemini)|  | 5. prod (Gemini) |
+------------------+  +------------------+  +------------------+  +------------------+  +------------------+
| +--------------+ |  | +--------------+ |  | Live URL:        |  | Live URL:        |  | Live URL:        |
| | PR #14 [≡]   | |  | | 9876abc  [≡] | |  | dev.demo.test/   |  | stage.demo.test/ |  | prod.demo.test/  |
| | Rename stock | |  | | Fix JVM pool | |  | java-inventory/  |  | java-inventory/  |  | java-inventory/  |
| | @jay · 12m   | |  | | @jay · 2h    | |  +------------------+  +------------------+  +------------------+
| | [✓Tests][✓CD]| |  | | [✓Cosign]    | |  | CURRENTLY LIVE:  |  | CURRENTLY LIVE:  |  | CURRENTLY LIVE:  |
| | [✓Trivy:0]   | |  | | [Risk: 24]   | |  | +--------------+ |  | +--------------+ |  | +--------------+ |
| | [◐ Train #18]| |  | | [DB Mig: No] | |  | | 9876abc  [≡] | |  | | 9876abc  [≡] | |  | | 5541a90  [≡] | |
| | [Diff] [...] | |  | | [Diff] [...] | |  | | ✓ Healthy    | |  | | ✓ Healthy    | |  | | ✓ Cosign OK  | |
| +--------------+ |  | +--------------+ |  | | Qwen 4: OK   | |  | | Gemini: OK   | |  | | Canary 50%   | |
|                  |  |                  |  | | [Logs]       | |  | | [Promote->]  | |  | | [====>    ]  | |
| +--------------+ |  | +--------------+ |  | +--------------+ |  | +--------------+ |  | | 🛡 HITL Req  | |
| | PR #15 [≡]   | |  | | 5541a90  [≡] | |  |                  |  |                  |  | +--------------+ |
| | Bump timeout | |  | | Init v1.2    | |  | [DROP ZONE:      |  | [DROP ZONE:      |  |                  |
| | @bot · 1h    | |  | | @jay · 1d    | |  |  Drop PR or SHA  |  |  Drop Commit SHA |  | [DROP ZONE:      |
| | [✕Timeout!]  | |  | | [✓Cosign]    | |  |  to deploy/      |  |  to promote or   |  |  Drop Signed SHA |
| | [✕Trivy:1 C] | |  | | [⚠ DB Mig!]  | |  |  rollback dev]   |  |  rollback stage] |  |  -> Opens HITL   |
| | [Diff] [...] | |  | | [Diff] [...] | |  |                  |  |                  |  |  Confirm Drawer] |
| +--------------+ |  | +--------------+ |  +------------------+  +------------------+  +------------------+
+------------------+  +------------------+
+---------------------------------------------------------------------------------------------------+
| [🗑 CLOSE / ARCHIVE PR DROP ZONE] — Visible & expanded when dragging an Open PR card               |
|     Drop PR card here to open Close/Archive Confirmation Dialog (Commits ignored with hint)       |
+---------------------------------------------------------------------------------------------------+
```

#### Drag-and-Drop State Machine & Exact Gate Visuals

| Interaction State | Visual Treatment | Tooltip / Screen Reader Announcement | Allowed Transitions |
| :--- | :--- | :--- | :--- |
| **`idle`** | Standard `--bg-surface-2` lane, subtle hairline border | N/A | Pick up PR card or Commit `<sha>` card |
| **`dragging`** | Card elevates (`opacity: 0.92`, `2px solid --focus-ring`); valid lanes show dashed highlight; `Close/Archive PR` zone expands for PRs | Live polite: `"Grabbed PR #14. Valid targets: main Commits, dev, Close PR."` | Move over swimlane or cancel (`Esc`) |
| **`drag-over-valid`** | **Green**: `2px dashed --status-healthy-border` + `--status-healthy-bg` fill + `✓` banner (`"Drop to open Merge Preview"` / `"Drop to open Prod HITL Promotion Drawer"`) | Live polite: `"Valid drop target: prod. Releasing opens HITL Confirmation Drawer."` | Release opens Confirmation Drawer (NEVER silent mutate!) |
| **`drag-over-blocked`** | **Red**: `2px solid --status-critical-border` + `--status-critical-bg` fill + anchored popover tooltip stating **exact** blocking reason | Live assertive: `"Blocked: PR #15 failed Trivy scan (1 CRITICAL CVE) and timeout budget check."` | Drop rejected; card snaps back cleanly |

**Explicit Blocked Drop Rules (Evaluated Client-Side for Immediate UX + Re-Verified Server-Side):**
1. **PR → `main` or `dev` blocked if**: CI tests failed, merge conflicts exist, Trivy `CRITICAL > 0`, CDCT (`make contract-check`) failed, Timeout/Retry-Storm budget violated (`upstream_timeout <= downstream_timeout * max_retries`), OR PR belongs to an incomplete **A2A Sync Train** (independent merge disabled).
2. **PR → `stage` or `prod` blocked**: PRs must merge to `main` first (`"Merge PR to main/dev first before promoting to stage/prod"`).
3. **Commit `<sha>` → `prod` blocked if**: Image lacks verified **Cosign signature**, Trivy `CRITICAL > 0`, commit not yet verified in `stage` (unless explicit Emergency Break-Glass Rollback to previously known-good `prod` SHA), OR another deploy lease is currently locked on `(prod, owner, repo)`.
4. **Commit `<sha>` → `Close / Archive PR` blocked**: Shows `"Only Open PR cards can be closed/archived"`.

#### Drop Confirmation Drawers (Native `<dialog>` via `showModal()`)

1. **Preview & Merge Drawer** (triggered when dropping PR → `main` or `dev`, or via keyboard `"Merge PR"`):
   - Header: `Merge PR #14 into main` (+ `"and auto-deploy to dev -> stage"` note if dropped on `dev`).
   - Inline **`vs-dark` Monaco Editor** in side-by-side diff mode (toggleable to unified diff for narrow screens) + file tree sidebar.
   - Verification Checklist pills: Unit Tests, OpenAPI/AsyncAPI Diff, CDCT, Timeout Budget, Trivy (`0 CRITICAL`), Syft SBOM, Cosign.
   - **Merge Strategy Radio Group**: `Squash and Merge` (default) | `Create Merge Commit` | `Rebase and Merge` + editable commit title/message.
   - Footer: `Cancel` (`type="button"`) + `Confirm Merge` (`POST /api/v1/repos/{o}/{r}/pulls/{index}/merge`).
2. **Promotion / Point-in-Time Rollback Confirmation Drawer** (triggered when dropping Commit `<sha>` → `dev` / `stage` / `prod`, forward OR backward):
   - Immediately calls `GET /api/v1/repos/{owner}/{repo}/commits/{sha}/preflight?target_env={env}` on open to hydrate authoritative server-verified preflight gates (never trusting stale client card state).
   - Header clearly states direction: **`Promote 9876abc -> prod`** OR **`Point-in-Time Rollback prod: 9876abc -> 5541a90`**.
   - **Safety & Supply-Chain Evidence Panel**:
     - Image Digest (`sha256:...`) + **Cosign Cryptographic Verification** (`✓ Verified against cosign-pub-key`)
     - **Trivy CVE Gate** (`CRITICAL: 0, HIGH: 1`) + Syft SBOM link
     - **Predictive Change Risk Score (`0–100`)** with contributing factors (diff size, past-incident files, `k8s/`/`auth/` paths) + resulting **Gateway API Canary Schedule** (`10% -> 50% -> 100%` if `< 70`; tightened `5% -> 25% -> 50% -> 100%` if `>= 70`)
     - **DB Migration Rollback Lock Banner**: If target/intermediate commits touch `migrations/*.sql`, displays amber/crimson warning `non_auto_rollbackable: Schema migration detected — explicit HITL required` (enforced even on `stage`!) and requires checking an explicit unchecked checkbox **`"I acknowledge forward-only DB schema migration risk"`** (`confirm_migration_risk: true`) before submission (`409 MIGRATION_CONFIRM_REQUIRED` if omitted).
   - **Authenticated HITL Section** (Mandatory on `prod` and on DB-migration-locked `stage`):
     - Displays `X-Operator-ID` (required), active BFF session status (`✓ Authenticated` or inline login trigger), `resourceVersion` lock token, `15m` approval TTL notice, and required `Reason / Ticket` text input.
     - Button: `Cancel` (`autofocus` for rollbacks) + `Approve & Execute Canary` (or `Queue HITL Approval`).
3. **Card Direct Actions & Keyboard Fallback Menu (`popover="auto"` via `...` button on every card)**:
   - **PR Card Menu**: `View Inline Monaco Diff`, `Open in VS Code (/code)`, `Approve PR`, `Request Changes`, `Merge PR -> main / dev...`, `Close / Archive PR...`, `Ask ADK about this PR`.
   - **Commit Card Menu**: `View Inline Monaco Diff`, `Promote to dev / stage / prod...`, `Rollback dev / stage / prod to this SHA...`, `Revert Commit (Opens Revert PR)`, `Cherry-Pick to Branch...`, `Tag Release (vX.Y.Z)...`, `Ask ADK about this Commit`.

---

### 5.3 Separate Environment Consoles: `/dev`, `/stage`, and `/prod`

#### Environment Differentiation Matrix (Strict Component Boundaries)

| Capability / UI Component | `/dev` | `/stage` | `/prod` |
| :--- | :---: | :---: | :---: |
| **Active LLM Provider Badge** | `LM Studio · Qwen 4` (local) | `Google Gemini` | `Google Gemini` |
| **Repo Lifecycle Badges (`blank`/`configured`/`active`/`detached`)** | Yes | Yes | Yes |
| **Clickable Path-Routed URL (`https://{env}.<domain>/<repo>/`)** | Yes | Yes | Yes |
| **Gateway API Canary Progress Bar & Abort** | Yes (auto) | Yes (auto; HITL if DB mig) | Yes (**HITL-gated**) |
| **SLO Error Budget & Multi-Window Burn-Rate Gauges** | Yes | Yes | Yes |
| **Golden Signals (RPS, 5xx, p99, Pods, HPA) & Synthetic Prober** | Yes | Yes | Yes |
| **GitOps Drift Badge** (`traffic-agent` ignored on `dev`/`stage`) | Yes | Yes | Yes |
| **Runtime Contract Violation Counter (`aiops_contract_violations_total`)** | Yes | Yes | N/A (validation runs in `dev`/`stage`) |
| **Write-Only App Secrets & Config Modal** | Immediate write | Immediate write | **HITL-queued (`15m` TTL + `resourceVersion`)** |
| **FinOps Right-Sizing Tips & "Open PR"** | Yes | Yes | Yes |
| **"Promote `<sha>` to Prod" CTA Button** | No | **YES** | No |
| **Telepresence Intercept Badge & "Intercept Locally" Command** | **YES** | **YES** | **STRICTLY ABSENT FROM DOM** |
| **Chaos Fault Injection ("Inject Chaos" Button & Modal)** | **YES** | **YES** | **STRICTLY ABSENT FROM DOM** |
| **Authenticated HITL Approval Queue & Inline Banners** | No | Conditional (DB mig lock) | **YES (Always visible when pending)** |

#### Wireframe — `/dev` and `/stage` (Showing `/stage` with Promote-to-Prod + Telepresence + Chaos)
```text
HEADER: [STAGE] Staging Environment   LLM: [Google Gemini]   Canaries: 1   Drift: 0   Intercepts: 1
        [Search services...]   Filter: [All*] [Active] [Blank] [Intercepted] [Drifted]

+---------------------------------------------------------------------------------------------------+
| node-orders-svc (admin)   [Node 22] [✓ Active]  [⇄ Intercepted -> Local (@jay · x-dev-user=jay)]  |
| Ingress: https://stage.demo.test/node-orders-svc/ [↗]  Synthetic: ✓ Up (21ms) · TLS: 312d         |
+---------------------------------------------------------------------------------------------------+
| DEPLOY & CANARY (Gateway API HTTPRoute)                 | SLO & GOLDEN SIGNALS (30d Window)       |
|  Active SHA: d4e5f6a  |  Canary: b901c22 (Risk: 32)     |  Error Budget Remaining: 98.4% [======] |
|  Traffic Split: Stable 50% | Canary 50%                 |  Burn Rate: 1h 0.4x (OK) | 6h 0.2x (OK) |
|  Step: [✓ 10%] ---> [◐ 50% Verifying] ---> [○ 100%]     |  RPS: 38.2 | 5xx: 0.02% | p99: 42ms     |
|  [Abort Canary]                                         |  Pods: 2/2 Ready | HPA: 2/10 | Drift: ✓ |
|                                                         |  Contract Violations (Runtime): 0 ✓     |
+---------------------------------------------------------+-----------------------------------------+
| [💡 FinOps Tip] P95 Mem 140Mi vs 512Mi limit (-58% idle). [Open Right-Sizing PR]                  |
+---------------------------------------------------------------------------------------------------+
| [Promote d4e5f6a to Prod ->] [Pipeline Board] [Logs] [Secrets & Config]                           |
| [⇄ Intercept Locally]        [⚡ Inject Chaos]       [Open in VS Code]                             |
+---------------------------------------------------------------------------------------------------+

+---------------------------------------------------------------------------------------------------+
| billing-worker (admin)   [—] [○ Blank]                                                            |
| Blank Repo (blank_minimal) — No K8s deployment yet. SLO, Synthetic Prober & Drift PAUSED.         |
| [Open in VS Code]  [Prompt to Scaffold]  [Pipeline Board]                                         |
+---------------------------------------------------------------------------------------------------+
```

#### Wireframe — `/prod` (Strict Hardened Surface — ZERO Telepresence, ZERO Chaos)
```text
HEADER: [PROD] Production Environment   LLM: [Google Gemini]
        [🛡 Prod Hardened: Chaos Blocked (3-Layer) · Telepresence Disabled · Cosign + HITL Enforced]

+===================================================================================================+
| [🛡] PENDING HITL APPROVALS (1) — Requires Bearer Token + X-Operator-ID                           |
| +-----------------------------------------------------------------------------------------------+ |
| | #APR-881 | PROD PROMOTE | admin/java-inventory-svc | 5541a90 -> 9876abc | TTL: [13:48 left]   | |
| | Supply Chain: [✓ Cosign Verified] [✓ Trivy: 0 CRITICAL] [Risk: 74 -> Canary 5->25->50->100%]  | |
| | DB Migration Lock: [✓ None]  |  Optimistic RV: rv-49182  |  Requested by: @jay (A2A Train#18) | |
| | Operator ID: [jay           ]  Reason: [Verified in stage; approving train #18          ]     | |
| |                                                [Inspect Diff]  [Reject]  [✓ Approve Rollout]  | |
| +-----------------------------------------------------------------------------------------------+ |
+===================================================================================================+

+---------------------------------------------------------------------------------------------------+
| java-inventory-svc (admin)   [Java 21] [✓ Active]   [▲ Drift: Out-of-Band Replicas 2->3]          |
| Ingress: https://prod.demo.test/java-inventory-svc/ [↗]  Synthetic: ✓ Up (19ms) · TLS: 312d       |
+---------------------------------------------------------------------------------------------------+
| DEPLOY & CANARY (Gateway API)                           | SLO & GOLDEN SIGNALS (30d Window)       |
|  Stable SHA: 5541a90 (Cosign ✓)  |  No active Canary    |  Error Budget Remaining: 99.1% [======] |
|  [Reconcile Drift (HITL)]                               |  Burn Rate: 1h 0.2x (OK) | 6h 0.1x (OK) |
|                                                         |  RPS: 112.4 | 5xx: 0.00% | p99: 31ms    |
|                                                         |  Pods: 3/3 Ready | HPA: 3/10            |
+---------------------------------------------------------+-----------------------------------------+
| [💡 FinOps Tip] JVM Heap P95 620Mi vs 1Gi Xmx — healthy; CPU request over-provisioned (-40%).     |
|                                                                          [Open Right-Sizing PR]   |
+---------------------------------------------------------------------------------------------------+
| [Pipeline Board]  [Logs]  [Secrets & Config (HITL)]  [Open in VS Code]                            |
| (NOTE: NO Telepresence button, NO Intercept badge, NO Chaos button rendered anywhere on /prod!)   |
+---------------------------------------------------------------------------------------------------+
```

#### Component Specifications for Environment Modals
1. **Write-Only App Secrets & Config Modal (`<dialog>` via `showModal()`, `closedby="none"` when dirty)**:
   - Tabs: `Write-Only Secrets` (K8s Secret `app-secrets-<repo>`) and `App Config` (K8s ConfigMap — non-sensitive key/values viewable & editable).
   - Secrets Table columns: `Key Name` | `Value Fingerprint` (e.g., `sha256:9f84c2e1…`) | `Last Updated` | `Updated By` | `Actions` (`Rotate`, `Delete`).
   - Add / Rotate Form: Supports batch or single `KEY_NAME` (`pattern="^[A-Z][A-Z0-9_]*$"`), `Secret Value` (`<input type="password" autocomplete="off">`, **no "show value" toggle for existing secrets**; optional eye toggle ONLY for typing a brand-new value before submit, cleared immediately upon submit). Submits `{"secrets":{"KEY":"VAL"},"reason":"..."}` via `PUT /api/v1/repos/{o}/{r}/envs/{env}/secrets`.
   - When opened from `/prod`: Shows violet HITL banner `"Production secret changes queue an Authenticated HITL Approval (15m TTL). Values are staged encrypted in an unmounted K8s Secret (app-secrets-<repo>-pending-<approval_id>, TTL GC on reject/expiry) — never stored in Postgres/SQLite/JetStream/RAM/logs/spans. Approval records carry ONLY key names + sha256_prefix."`
2. **Telepresence Intercept Popover (`/dev` & `/stage` ONLY)**:
   - Displays pre-filled, copyable commands using the service's declared container port and current `X-Operator-ID`:
     ```bash
     telepresence connect
     telepresence intercept node-orders-svc -n stage --port 3001:3001 --http-header x-dev-user=jay
     ```
   - Includes a one-click **`Copy Commands`** button (announces `"Copied Telepresence intercept command to clipboard"` via polite ARIA live region) and notes that the GitOps Drift Detector ignores the injected `traffic-agent` sidecar.
3. **Chaos Fault Injection Modal (`/dev` & `/stage` ONLY)**:
   - Radio cards for fault scenarios: `OOM Memory Leak`, `HTTP 500 Burst`, `p99 Latency Spike`, `CrashLoopBackOff`, `Out-of-Band K8s Drift`.
   - Parameters: `Target Service`, `Duration (30s–300s)`, `Intensity`, and `Register Ground Truth for /evals` (checked by default so Chaos runs score `LM Studio Qwen 4` vs `Gemini` automatically).
   - Clicking **`Inject Fault`** calls `POST /api/v1/chaos/{env}/{owner}/{repo}` (keeping `{env}` in the URL path so reverse-proxy, audit logs, and Layer-1 `prod` blocking inspect the route directly).
4. **HITL Approval Banner Edge-Case Handling (`/prod`)**:
   - **Live TTL Countdown (`tabular-nums`)**: Ticks every second from `expires_at - now`. At `< 2:00`, switches border to amber; at `00:00`, disables Approve button and displays `"Approval Expired — Re-trigger action from Pipeline or Stage"`.
   - **Optimistic `resourceVersion` Conflict (`409 Conflict`)**: If cluster/target state changed since approval was queued, shows inline conflict callout explaining what changed (e.g., `"Newer deploy detected; expected rv-49182, found rv-49195"`) with a `"Refresh & Re-evaluate"` CTA.

---

### 5.4 `/repos/{owner}/{repo}/logs` — Per-Repo Isolated Log Console & Side-by-Side RCA Workbench

#### Wireframe Layout
```text
HEADER: admin/python-ml-risk-svc / Log Triage Console    Env: [dev*] [stage] [prod]   [Pipeline Board]
+---------------------------------------------------------------------------------------------------+
| FILTER TOOLBAR                                                                                    |
| Pod: [python-ml-risk-7d8c-x9k2 (CrashLoop) v]  Container: [app v]                                 |
| Level: [ALL] [INFO] [WARN] [ERROR*] [FATAL*]   Regex: [ZeroDivision|timeout|500        ] (14 hits)|
| [|| Pause Auto-Scroll (+12)]  [⚡ Jump to Crash (Previous: true)]  [↗ Open in Grafana Loki]       |
+---------------------------------------------------------------------------------------------------+
| LIVE ISOLATED LOG STREAM (60% width)              | CONTEXT WORKBENCH (40% width)                 |
| (Hydrated: 200-line tail -> Filtered SSE stream)  | [ADK RCA Insights*] [Profiler] [PR Diff]      |
| ------------------------------------------------- | --------------------------------------------- |
| 20:11:04.112 [INFO ] req_id=9f1 trace=4a91c...    | [!] ACTIVE ROOT INCIDENT: INC-402 (prod/dev)  |
|   POST /score payload_size=412B                   | Root Culprit: python-ml-risk-svc (Confidence  |
| 20:11:04.118 [WARN ] trace=4a91c... [↗ Jaeger]    | 94%) — Collapsed 2 downstream alerts (Node,   |
|   auth_hdr=[REDACTED:SECRET] email=[REDACTED:PII:EMAIL] | Go).                                    |
| 20:11:04.124 [ERROR] trace=4a91c... [↗ Jaeger]    |                                               |
|   ValueError: feature_vec empty in risk_model.py  | Span Link: Deploy T1 (7788ef0) -> Inc T2      |
| 20:11:04.125 [FATAL] Previous Container Crash     |                                               |
|   Traceback (most recent call last):              | Episodic Memory Match (0.91 cosine):          |
|     File "/app/scorer.py", line 88, in score      |  - PM-112: Empty vector guard missing (fixed) |
|     ZeroDivisionError: division by zero           |                                               |
|                                                   | Proposed Fix: PR #22 (aiops/fix-inc-402)      |
| [v Jump to Latest (+12 buffered)]                 | [View Monaco PR Diff] [Open Branch in VS Code]|
|                                                   |                                               |
|                                                   | Ask ADK about these logs:                     |
|                                                   | [Why did line 88 fail on empty payload?  ][->] |
+---------------------------------------------------+-----------------------------------------------+
```

#### Component Specifications for `/logs`
- **Strict Per-Repo Isolation**: All REST tail queries and SSE subscriptions filter strictly by `(env, owner, repo)` on the server (`services/ui-dashboard` enforces subject scoping `aiops.logs.{env}.{owner}.{repo}.*`).
- **DLP Redaction Chips**: Canonical tokens emitted by the 4-boundary DLP scrubber (`[REDACTED:SECRET]`, `[REDACTED:PII:EMAIL]`, `[REDACTED:PII:PAN]`, `[REDACTED:PII:SSN]`) are matched via `/\[REDACTED:(SECRET|PII)(?::[A-Z_]+)?\]/g` and rendered as distinct non-alarm slate/amber monospace chips so engineers visually confirm DLP protection without clutter.
- **`Jump to Crash (Previous: true)` & Zero-RBAC Split**:
  - `GET /api/v1/repos/{o}/{r}/logs/tail?previous=false` is served **directly by `services/ui-dashboard`** reading JetStream `AIOPS_LOGS` (zero K8s RBAC).
  - Clicking **`Jump to Crash (Previous: true)`** issues `GET /api/v1/repos/{o}/{r}/logs/tail?env={env}&pod={pod}&container={c}&previous=true&limit=200`. `services/ui-dashboard` **MUST reverse-proxy `previous=true` requests to `services/adk-orchestrator`**, which calls `ClusterReader.StreamPodLogs(Previous: true)` + Boundary #1 DLP scrubbing (preserving `ui-dashboard`'s strict zero K8s RBAC boundary!). The UI renders a crimson top divider `"Showing Terminated Container Tail (Previous: true)"` and pauses live scroll so the crash stack trace stays pinned.
- **Pause / Resume Auto-Scroll**: Manually scrolling upward automatically pauses auto-scroll and shows a sticky bottom pill `"Auto-scroll paused (+N new lines) — Resume"`. Client ring buffer caps rendered DOM rows (virtualized list up to 2,000 lines) to guarantee smooth 60fps INP/scrolling.
- **`Open in Grafana Loki` Deep-Link**: Opens `https://grafana.<domain>/explore?theme=dark&...` pre-populated with exact LogQL `{env="<env>", owner="<owner>", repo="<repo>", pod="<pod>"} |~ "<regex>"` for 7–30d historical search.
- **Workbench Tab 2 — Polyglot Profiler Hotspots**: Calls `POST /api/v1/repos/{o}/{r}/envs/{env}/profiler/snapshot` via `pkg/telemetry/profiler.go`. Renders runtime-appropriate profile diagnostics (`source` enum: `pprof` \| `v8_heap` \| `actuator_threaddump` \| `tracemalloc`):
  - **Go**: `/debug/pprof` CPU/heap top functions & goroutine count
  - **Node.js**: V8 `/debug/heap` top constructors & event-loop lag
  - **Java**: `/actuator/threaddump` blocked threads + Micrometer JVM OldGen/Metaspace bar
  - **Python**: `tracemalloc` `/debug/memory` top file/line allocations
- **Workbench Tab 3 — Inline `vs-dark` Monaco PR Diff**: Renders read-only diff of the latest commit or active ADK Fix PR without leaving `/logs`, with **`Edit Branch in VS Code`** linking directly to `/code?repo={owner}/{repo}&branch={branch}`.

---

### 5.5 `/code` — Embedded Dark Mode `openvscode-server`

```text
+---------------------------------------------------------------------------------------------------+
| [>] VS CODE WORKSPACE   Repo: [admin/node-orders-svc v]   Branch: feat/sync-train-18              |
| [✓ workspace-sync: synced 4s ago (d4e5f6a)]   [🔒 Zero K8s RBAC · Scoped Gitea PAT]   [↗ Pop Out] |
+---------------------------------------------------------------------------------------------------+
|                                                                                                   |
|   <iframe src="https://code.<domain>/?folder=/home/workspace/admin/node-orders-svc&theme=dark"    |
|           title="OpenVSCode Server — admin/node-orders-svc"                                       |
|           allow="clipboard-read; clipboard-write" />                                              |
|                                                                                                   |
|   (Server pre-configures Default Dark Modern theme; Safari explicit dark theme synced via URL)    |
+---------------------------------------------------------------------------------------------------+
```

- **Safari Dark-Mode Iframe Mitigation**: Per Modern Web Guidance, Safari does not inherit parent `color-scheme` inside iframes. `openvscode-server` is provisioned with `"workbench.colorTheme": "Default Dark Modern"` in user settings AND `/code` passes explicit dark theme query parameters so no light flash occurs in Safari, Chrome, or Firefox.
- **CSP & TLS Fallback Overlay**: If the iframe fails to load within 6s (e.g., user has not yet trusted the self-signed Root CA in macOS Keychain for `code.<domain>`), display a non-blocking banner with one-click `"Open https://code.<domain> directly to accept cert"` and CLI command to inspect `ca.crt`.

---

### 5.6 `/grafana` — Embedded Dark Mode Grafana OSS (4 Provisioned Dashboards)

```text
+---------------------------------------------------------------------------------------------------+
| [~] GRAFANA OBSERVABILITY (grafana.<domain>)                                     [↗ Open Grafana] |
| Tabs: [1. Rollout & Platform*] [2. Multi-Repo Logs (Loki)] [3. Network Traffic] [4. Contracts]    |
| Filter Propagation:  Env: [All v]   Repo: [All v]   Range: [Last 1h v]                            |
+---------------------------------------------------------------------------------------------------+
|                                                                                                   |
|   <iframe src="https://grafana.<domain>/d/aiops-rollout-progress?theme=dark&kiosk=tv&..."         |
|           title="Grafana — AIOps Rollout & Platform Progress" />                                  |
|                                                                                                   |
+---------------------------------------------------------------------------------------------------+
```

**4 GitOps-Provisioned Dashboard Tabs (Exact UIDs):**
1. **`aiops-rollout-progress`** (*AIOps Rollout & Platform Progress*): Gateway API Canary weights (`10%→50%→100%`), A2A Sync Train status, DORA charts, LLM latency/USD (`Qwen 4` vs `Gemini`), NATS JetStream & PostgreSQL/SQLite health.
2. **`aiops-loki-logs`** (*Multi-Repo Log & Trace Explorer — Loki*): Filterable by `env`, `owner`, `repo`, `pod`, `level` with clickable `trace_id` → Jaeger trace jump.
3. **`aiops-network-traffic`** (*Network & East-West Traffic Monitor*): OTel Collector `spanmetrics` east-west RPS/5xx/p99 + **Grafana Node Graph**, Traefik north-south bandwidth/TLS, CoreDNS `:9153` latency/`NXDOMAIN`/`SERVFAIL`, and Synthetic DNS/TCP/TLS/TTFB timing.
4. **`aiops-contract-health`** (*Service-to-Service Contract Health*): CDCT pass rates, `aiops_contract_violations_total` runtime schema drift, timeout/retry-storm budget status, and blocked breaking PRs.

- **Security & First-Visit Authenticated Login UX**: Grafana runs with randomized `observability/grafana-admin-secret` (zero anonymous access), `GF_USERS_DEFAULT_THEME=dark`, `GF_USERS_ALLOW_SIGN_UP=false`, `GF_SECURITY_COOKIE_SAMESITE=none`, `GF_SECURITY_COOKIE_SECURE=true`, and dynamic `frame-ancestors 'self' https://ui.<domain>` (omitting `X-Frame-Options`). Because first-visit users must authenticate into Grafana once per browser session, `/grafana` includes a compact **`Grafana Login Help`** popover button displaying the operator command (`kubectl -n observability get secret grafana-admin-secret -o jsonpath='{.data.admin-password}' | base64 -d`) and an `"Open Grafana Login in New Tab"` fallback if browser third-party cookie restrictions block embedded sign-in.

---

### 5.7 `/incidents` — Causal Dependency Graph, Episodic Memory & Human RCA Feedback

```text
HEADER: INCIDENTS & CAUSAL RCA   Filter: [Open (1)*] [Awaiting HITL] [Resolved]  Env: [All v]  [Chaos Only]
+---------------------------------------+-----------------------------------------------------------+
| INCIDENT FEED (35%)                   | INCIDENT DETAIL: INC-402 (65%)                            |
| +-----------------------------------+ | [✕ CRITICAL] Root: python-ml-risk-svc  | Env: dev (Qwen 4)|
| |* INC-402 · CRITICAL · 4m ago      | | Collapsed Alerts: 3 -> 1 Root Incident                    |
| |  Root: python-ml-risk-svc         | |   Victim 1: node-orders-svc (HTTP 502 downstream)         |
| |  Collapsed 2 downstream alerts    | |   Victim 2: go-gateway-svc  (HTTP 500 downstream)         |
| |  [dev] [Chaos: HTTP 500 Burst]    | +-----------------------------------------------------------+
| +-----------------------------------+ | CAUSAL DEPENDENCY SUBGRAPH      [Graph*] [Semantic Table] |
| |  INC-401 · RESOLVED · 2h ago      | |  [go-gateway (Victim)] -> [node-orders (Victim)]          |
| |  Root: java-inventory-svc (OOM)   | |        `-> [java-inv (OK)]    `-> [python-ml (CULPRIT ✕)] |
| |  RCA Feedback: ✓ Accurate         | |  Trace Links: [T1 Deploy] -> [T2 Incident] -> [T3 Rollbk] |
| +-----------------------------------+ +-----------------------------------------------------------+
|                                       | EVIDENCE & EPISODIC MEMORY (Hybrid RAG)                   |
|                                       | - Breaking Commit: 7788ef0 ("Optimize feature parser")    |
|                                       | - Profiler: python tracemalloc / scorer.py:88             |
|                                       | - RAG Match #1 (0.91): PM-112 Empty Feature Guard         |
|                                       | - RAG Match #2 (0.84): runbooks/python-fastapi-500.md     |
|                                       | [Inspect Isolated Logs] [View Fix PR #22] [Postmortem ->] |
|                                       +-----------------------------------------------------------+
|                                       | HUMAN RCA FEEDBACK (Updates Episodic Memory & /evals)     |
|                                       | Was this Root Cause Analysis accurate?                    |
|                                       |   [👍 Accurate RCA]   [👎 Wrong RCA — Add Correction]     |
|                                       | (If Wrong RCA selected, expands required form:)           |
|                                       |   Actual Root Service: [node-orders-svc v]                |
|                                       |   Correction Note: [Upstream timeout misconfigured...]    |
|                                       |                              [Submit Correction Feedback] |
+---------------------------------------+-----------------------------------------------------------+
```

- **Human Feedback Loop**: Submitting `Accurate` or `Wrong RCA + Correction Note` (`POST /api/v1/incidents/{id}/feedback`) immediately persists to `store.MemoryStore` (PostgreSQL `pgvector`+`tsvector` in HA / SQLite `FTS5`+vector in Lite), marks the incident card with its verified feedback badge, and recalculates accuracy metrics on `/evals`.

---

### 5.8 `/reports` — Deterministic Executive & Compliance Reports

```text
HEADER: EXECUTIVE & COMPLIANCE REPORTS   [🔒 Deterministic Metrics · Zero LLM Hallucination]
        Range: [7d] [30d*] [90d]   Repo: [All Repos v]   Env: [All v]
        [↓ Export Markdown (.md)]   [↓ Export JSON (.json)]   [Copy SRE MCP Endpoint]

TABS: [DORA*] [SLO & Availability] [Security & Supply-Chain] [FinOps] [Postmortem Archive] [AI Eval]
+---------------------------------------------------------------------------------------------------+
| KPI SUMMARY STRIP (DORA — Last 30 Days)                                                           |
| +--------------------+ +--------------------+ +--------------------+ +--------------------+       |
| | Deploy Frequency   | | Lead Time (PR->Prd)| | Change Failure Rate| | MTTR               |       |
| | 4.2 / day          | | 18m 40s            | | 4.8%               | | 6m 12s             |       |
| +--------------------+ +--------------------+ +--------------------+ +--------------------+       |
|                                                                                                   |
| RESPONSIVE DATA TABLE (<div tabindex="0" role="region" aria-labelledby="dora-tbl-cap">)           |
| Repo                 | Env   | Deploys | Lead Time | CFR   | MTTR   | Last Verified SHA           |
| ---------------------+-------+---------+-----------+-------+--------+---------------------------- |
| go-gateway-svc       | prod  | 14      | 21m       | 0.0%  | —      | 8f12e01 (Cosign ✓)          |
| node-orders-svc      | prod  | 19      | 16m       | 5.2%  | 5m 10s | d4e5f6a (Cosign ✓)          |
| java-inventory-svc   | prod  | 11      | 24m       | 9.1%  | 7m 30s | 5541a90 (Cosign ✓)          |
| python-ml-risk-svc   | prod  | 16      | 14m       | 0.0%  | —      | 7788ef0 (Cosign ✓)          |
+---------------------------------------------------------------------------------------------------+
```

**Required Tab Coverage (1-to-1 with `/api/v1/reports/*`):**
1. **DORA** (`/api/v1/reports/dora`): Deployment Frequency, Lead Time, Change Failure Rate, MTTR per repo/env.
2. **SLO & Availability** (`/api/v1/reports/slo`): 30d Error Budget remaining, fast/slow burn events, Synthetic Blackbox uptime %, TLS cert expiry countdown.
3. **Security & Supply-Chain** (`/api/v1/reports/security`): Trivy CVE counts (`CRITICAL`/`HIGH`/`MEDIUM`), Cosign signature pass/fail rate, Syft SBOM download links, GitOps Drift count, 4-boundary DLP redaction totals, and **Control Plane Backup Freshness** (Postgres/SQLite + Gitea + Root CA checksum).
4. **FinOps** (`/api/v1/reports/finops`): VictoriaMetrics P95 CPU/Mem vs requests/limits, JVM heap/OOM risk flags, idle waste %, right-sizing PR status.
5. **Postmortem Archive** (`/api/v1/reports/postmortems` for searchable index + `/api/v1/reports/postmortem/{id}` for detail): Searchable archive rendering full timeline, causal graph, breaking commit SHA, profiler hotspots, evidence logs, Fix PR, and action items.
6. **AI Governance & Eval** (`/api/v1/reports/ai-eval`): `Qwen 4` vs `Gemini` RCA accuracy, false-positive rate, MTTD/MTTR delta, token & USD spend, HITL approval latency.

*(If an optional AI Executive Narrative box is requested, it is visually separated in a bordered `<aside>` explicitly badged `"AI-Generated Summary (Non-Authoritative)"` so deterministic figures are never confused with LLM prose.)*

---

### 5.9 `/evals` — AI Model Evaluation Scoreboard (`LM Studio Qwen 4` vs. `Google Gemini`)

```text
HEADER: AI EVALUATION SCOREBOARD & LLM COST GOVERNANCE            Range: [30d*]  [Export AI Eval Report]
+---------------------------------------------------------------------------------------------------+
| DAILY GEMINI SPEND CAP: $4.20 / $10.00 (42%) [================>                      ] Status: OK |
| Guardrails: max_tool_calls=8 · max_llm_turns=6 · DLP Prompt Redactor: Active (142 redactions)     |
+---------------------------------------------------------------------------------------------------+

SIDE-BY-SIDE PROVIDER COMPARISON
+-----------------------------------------------+ +-------------------------------------------------+
| LOCAL LM STUDIO · Qwen 4  (dev environment)   | | GOOGLE GEMINI  (stage & prod environments)      |
| --------------------------------------------- | | ----------------------------------------------- |
| RCA Accuracy (Ground Truth):  86.4%  (19/22)  | | RCA Accuracy (Ground Truth):  95.8%  (23/24)    |
| False-Positive Rate:           6.2%           | | False-Positive Rate:           1.8%             |
| Median MTTD / MTTR:           14s / 2m 18s    | | Median MTTD / MTTR:           11s / 1m 42s      |
| Avg Tool Calls / Turns:       4.1 / 3.2       | | Avg Tool Calls / Turns:       3.6 / 2.8         |
| Total Tokens / Est. Cost:     1.8M / $0.00    | | Total Tokens / Est. Cost:     920K / $4.20      |
+-----------------------------------------------+ +-------------------------------------------------+

EVALUATION & CHAOS REPLAY RUNS (Accessible Responsive Table)
Run ID | Scenario               | Provider / Model   | Ground Truth    | Predicted       | Result  | Cost
-------+------------------------+--------------------+-----------------+-----------------+---------+------
EV-94  | Python 500 Cascade     | LM Studio / Qwen 4 | python-ml-risk  | python-ml-risk  | ✓ Match | $0.00
EV-93  | Java JVM OOM           | Google Gemini      | java-inventory  | java-inventory  | ✓ Match | $0.14
EV-92  | Go Goroutine/Heap Leak | LM Studio / Qwen 4 | go-gateway-svc  | node-orders-svc | ✕ Overr | $0.00
EV-91  | Out-of-Band Drift      | Google Gemini      | node-orders-svc | node-orders-svc | ✓ Match | $0.09
```

- **Circuit-Breaker States**: When `daily_gemini_usd_cap` hits `>= 80%`, the cap bar shifts to amber `--status-drift-border`; at `100%`, shifts to crimson `--status-critical-border` with badge `"Gemini Cap Reached — Escalating New Incidents to Humans"` (`HTTP 429`).

---

## 6. State Hydration, `/api/*` Contracts & All 9 End-to-End User Flows

### 6.1 Exact UI State Hydration & Streaming Lifecycle

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser (Dark Mode UI)
    participant UI as services/ui-dashboard (HPA 2..10)
    participant KV as NATS JetStream KV + Streams
    participant O as services/adk-orchestrator

    B->>UI: GET /api/v1/ui-config (or read inline #aiops-config JSON)
    UI-->>B: {base_domain, profile, urls, operator_hints}

    opt Operator Sign-In (BFF Session for SSE + Proxied Mutations)
        B->>UI: POST /api/v1/auth/session {operator_id, token}
        UI->>O: Verify Bearer token
        UI-->>B: Set-Cookie: __Host-aiops_session=...; HttpOnly; Secure; SameSite=Lax; Path=/
    end

    B->>UI: GET /api/v1/state/snapshot
    UI->>KV: Read buckets (aiops_health, aiops_repos, aiops_deployments, aiops_canaries, aiops_drift, aiops_approvals, aiops_sync_trains, aiops_intercepts, aiops_leases)
    KV-->>UI: Latest KV revisions + stream head_seq
    UI-->>B: Atomic JSON snapshot (zero blank-screen flicker)

    opt User navigates to /repos/{owner}/{repo}/logs
        B->>UI: GET /api/v1/repos/{o}/{r}/logs/tail?env={e}&limit=200&previous=false
        UI->>KV: Fetch last <=200 DLP-scrubbed lines directly from AIOPS_LOGS
        UI-->>B: {lines[<=200], last_seq}
        Note over B,O: If previous=true ("Jump to Crash"), ui-dashboard reverse-proxies to adk-orchestrator -> ClusterReader + DLP (ui-dashboard stays ZERO K8s RBAC)
    end

    B->>UI: EventSource GET /api/v1/events/stream?scope={route}&env={e}&owner={o}&repo={r}&last_seq={seq} (Cookie: __Host-aiops_session)
    UI->>KV: Filtered JetStream subscription (subject-scoped per route/repo)
    loop Live Stream + 15s keepalive
        KV-->>UI: Event (deploy, canary, drift, approval, sync_train, log, incident)
        UI-->>B: SSE id:<seq> event:<type> data:<json>
    end

    par Independent Dead-Man's Switch (Orchestrator beats every 10s [60s KV TTL]; ui-dashboard checks every 5s)
        UI->>KV: Get aiops_health/adk-orchestrator
        alt Age > 30s (3 missed beats) OR NATS unreachable
            UI-->>B: SSE event:deadman_state {status:"unreachable", stale_seconds:N}
        end
    end

    Note over B,UI: On SSE Disconnect -> Exponential Backoff w/ Full Jitter (1s, 2s, 4s, 8s, 16s, cap 30s)
    B->>UI: Reconnect with Last-Event-ID: <last_seq>
    alt Gap exceeds JetStream hot ring buffer
        UI-->>B: SSE event:resync_required -> Browser re-runs GET /api/v1/state/snapshot (+ 200-line tail if on /logs)
    end
```

**JetStream KV Bucket & Key Naming Contract (NATS-Safe Tokens Only — No `/` in Keys):**

| KV Bucket | Key Pattern | Primary UI Consumers |
| :--- | :--- | :--- |
| `aiops_health` | `adk-orchestrator` (`10s` beat / `60s` TTL), `a2a-sync-agent`, `incident-engine`, `nats_raft`, `storage_status`, `backup_status`, `tls_expiry` | `/` Full Self-Health Strip & Independent Dead-Man's Switch (`> 30s` = 3 missed beats) |
| `aiops_repos` | `{owner}.{repo}` (`state`: `blank` \| `configured` \| `active` \| `detached`) | `/`, `/dev`, `/stage`, `/prod`, Left Nav Rail |
| `aiops_deployments` | `{env}.{owner}.{repo}` | `/`, `/dev`, `/stage`, `/prod`, `/pipeline` |
| `aiops_canaries` | `{env}.{owner}.{repo}` | `/dev`, `/stage`, `/prod`, `/pipeline` |
| `aiops_drift` | `{env}.{owner}.{repo}` | `/dev`, `/stage`, `/prod` |
| `aiops_intercepts` | `{env}.{owner}.{repo}` (`dev` & `stage` ONLY) | `/dev`, `/stage` |
| `aiops_approvals` | `{approval_id}` (TTL `15m`, `resource_version`) | `/prod`, `/pipeline`, Top Bar HITL badge |
| `aiops_sync_trains` | `{sync_train_id}` | `/`, `/pipeline` A2A Sync Train Banner |
| `aiops_incidents` | `{incident_id}` | `/incidents`, `/logs` RCA tab, Top Bar alert badge |
| `aiops_workspace_sync` | `{owner}.{repo}` | `/code` live sync status pill |
| `aiops_leases` | `lease.{env}.{owner}.{repo}` & `train.{sync_train_id}` (atomic KV CAS deploy & train leases) | `/pipeline` blocked-drop lock indicator, `/dev`, `/stage`, `/prod` |

**SSE Event Taxonomy (`/api/v1/events/stream`):**
- `deadman_state`, `health.updated`, `repo.state_changed`, `deployment.updated`, `canary.progressed`, `drift.detected`, `intercept.changed`, `approval.created`, `approval.resolved`, `sync_train.updated`, `incident.updated`, `prompt.step`, `log.line` (ONLY emitted when `scope=logs` & filtered to `{env, owner, repo}`), `eval.completed`, `resync_required`.

---

### 6.2 Canonical `/api/*` BFF & Reverse-Proxy JSON Request/Response Contracts

Browser clients authenticate once via `POST /api/v1/auth/session` (receiving `HttpOnly; Secure; SameSite=Lax; Path=/` `__Host-aiops_session` cookie). `services/ui-dashboard` serves **BFF Native** endpoints directly from JetStream KV/streams and translates the session cookie into upstream headers on every **Reverse-Proxied** request to `services/adk-orchestrator` (direct CLI/API callers may also supply headers directly):
```http
Authorization: Bearer <operator-token>
X-Operator-ID: <operator-id>
Content-Type: application/json
```

**Standard Error Envelope (All Non-2xx Responses):**
```json
{
  "error": {
    "code": "CONFLICT_RESOURCE_VERSION",
    "message": "Approval APR-881 is stale: expected resourceVersion rv-49182, current is rv-49195.",
    "details": { "expected_rv": "rv-49182", "current_rv": "rv-49195" },
    "retryable": false,
    "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
  }
}
```

**Canonical HTTP Status & Machine Error Code Semantics Enforced by UI Handlers:**
- `401 Unauthorized` → Opens Operator Session/Login `<dialog>` (`POST /api/v1/auth/session`) without losing form state.
- `403 Forbidden` → `CHAOS_FORBIDDEN_IN_PROD` (or policy block callout).
- `409 Conflict` → `LEASE_LOCKED` (deploy lease busy), `CONFLICT_RESOURCE_VERSION` (stale HITL `resourceVersion`), `MERGE_CONFLICT`, `SYNC_TRAIN_BLOCKED` (breaking A2A Sync Train requires unified merge), or `MIGRATION_CONFIRM_REQUIRED` (explicit `confirm_migration_risk: true` checkbox needed).
- `410 Gone` → `APPROVAL_EXPIRED` (15m HITL TTL elapsed), prompting re-trigger.
- `422 Unprocessable Entity` → `COSIGN_VERIFY_FAILED`, `TRIVY_CRITICAL_BLOCK`, or `TIMEOUT_BUDGET_VIOLATION`.
- `429 Too Many Requests` → `LLM_BUDGET_CAP_REACHED` (`daily_gemini_usd_cap` exhausted) or `ROLLBACK_COOLDOWN_ACTIVE` (`10m` cooldown).
- `503 Service Unavailable` → Triggers degraded/orchestrator-unreachable notice.

#### Endpoint Contract Reference

| Endpoint | Owner | Method | Request JSON / Query | Response JSON (`200` / `201` / `202`) |
| :--- | :---: | :---: | :--- | :--- |
| `/api/v1/ui-config` | `UI BFF` | `GET` | — | `{"base_domain":"demo.test","profile":"ha","urls":{"ui":"https://ui.demo.test","gitea":"https://gitea.demo.test","code":"https://code.demo.test","grafana":"https://grafana.demo.test","mcp":"https://ui.demo.test/mcp"},"llm_by_env":{"dev":"LM Studio (Qwen 4)","stage":"Google Gemini","prod":"Google Gemini"}}` |
| `/api/v1/auth/session` | `UI BFF` | `POST` / `DELETE` | `POST`: `{"operator_id":"jay","token":"<bearer>"}` | `POST`: `200 {"authenticated":true,"operator_id":"jay"}` + `Set-Cookie: __Host-aiops_session=...; HttpOnly; Secure; SameSite=Lax; Path=/` · `DELETE`: `204` + `Clear-Site-Data: "cookies", "storage", "cache"` |
| `/api/v1/state/snapshot` | `UI BFF` | `GET` | — | `{"head_seq":9421,"deadman":{"status":"healthy","last_beat_unix":1796655600,"stale_seconds":3},"health":{"adk-orchestrator":{...},"a2a-sync-agent":{...},"incident-engine":{...},"nats_raft":{...},"storage_status":{...},"backup_status":{...},"tls_expiry":{...}},"repos":[...],"deployments":{...},"canaries":{...},"drift":{...},"intercepts":{...},"approvals":[...],"sync_trains":[...],"open_incidents":[...],"leases":{...}}` |
| `/api/v1/events/stream` | `UI BFF` | `GET` | `?scope={route}&env={e}&owner={o}&repo={r}&last_seq={seq}` | `text/event-stream` (`__Host-aiops_session` cookie auth; filtered JetStream fanout + 15s keepalive + Dead-Man's Switch events) |
| `/api/v1/topology` | `Proxy` | `GET` | `?env=dev\|stage\|prod` | `{"env":"dev","nodes":[{"owner":"admin","repo":"go-gateway-svc","language":"go","sha":"a1b2c3d","state":"active","contract_violations":0,"netpol_synced":true,"sync_train_id":"TRAIN-18"}],"edges":[{"from":"go-gateway-svc","to":"node-orders-svc","rps":42.1,"p99_ms":18,"error_rate":0.0,"timeout_budget_ok":true,"netpol_allowed":true}]}` |
| `/api/v1/repos/create` | `Proxy` | `POST` | `{"owner":"admin","repo":"billing-worker","description":"...","init_mode":"blank_minimal","starter_pack":"none"}` (`init_mode`: `blank_minimal` \| `blank_empty`; `starter_pack`: `none` \| `go` \| `node` \| `java` \| `python`) | `{"owner":"admin","repo":"billing-worker","state":"blank","gitea_url":"https://gitea.<d>/admin/billing-worker","vscode_url":"https://code.<d>/?folder=/home/workspace/admin/billing-worker","starter_pr_url":null}` |
| `/api/v1/repos/discover` | `Proxy` | `GET` | — | `{"repos":[{"owner":"admin","repo":"legacy-svc","has_aiops_yaml":false,"has_ci_workflow":false,"has_openapi":true,"detected_envs":["dev","stage"]}]}` |
| `/api/v1/repos` | `Proxy` | `POST` | `{"owner":"admin","repo":"legacy-svc","auto_scaffold_pr":true}` | `{"owner":"admin","repo":"legacy-svc","state":"configured","scaffold_pr_number":1,"ingress_urls":{"dev":"https://dev.<d>/legacy-svc/","stage":"https://stage.<d>/legacy-svc/","prod":"https://prod.<d>/legacy-svc/"}}` |
| `/api/v1/repos/{owner}/{repo}` | `Proxy` | `DELETE` | `?teardown=false\|true` | `{"status":"detached","teardown":true,"deleted_envs":["dev","stage"],"prod_hitl_approval_id":"APR-890"}` (`prod_hitl_approval_id` null when `teardown=false`) |
| `/api/v1/repos/{o}/{r}/envs/{env}/secrets` | `Proxy` | `GET` | — | `{"env":"stage","secret_name":"app-secrets-node-orders-svc","items":[{"key":"STRIPE_KEY","sha256_prefix":"sha256:9f84c2e1","updated_at":"...","updated_by":"jay"}]}` *(NEVER returns plaintext!)* |
| `/api/v1/repos/{o}/{r}/envs/{env}/secrets` | `Proxy` | `PUT` | `{"secrets":{"STRIPE_KEY":"sk_live_..."},"reason":"quarterly rotation"}` | On `dev`/`stage`: `{"status":"applied","secret_name":"app-secrets-node-orders-svc","items":[{"key":"STRIPE_KEY","sha256_prefix":"sha256:4a11b09c"}]}` · On `prod`: `202 {"status":"hitl_pending","approval_id":"APR-891","staged_secret_name":"app-secrets-node-orders-svc-pending-APR-891","expires_at":"...","resource_version":"rv-49201"}` |
| `/api/v1/repos/{o}/{r}/envs/{env}/secrets/{key}` | `Proxy` | `DELETE` | `{"reason":"decommissioned key"}` | On `dev`/`stage`: `{"status":"deleted","key":"STRIPE_KEY"}` · On `prod`: `202 {"status":"hitl_pending","approval_id":"APR-892","expires_at":"...","resource_version":"rv-49202"}` |
| `/api/v1/repos/{o}/{r}/envs/{env}/config` | `Proxy` | `GET` / `PUT` | `PUT`: `{"entries":{"LOG_LEVEL":"info","CACHE_TTL":"30s"},"reason":"..."}` | `GET`: `{"env":"stage","entries":{"LOG_LEVEL":"info"}}` · `PUT`: `200 {"status":"applied"}` (`dev`/`stage`) or `202 {"status":"hitl_pending",...}` (`prod`) |
| `/api/v1/repos/{o}/{r}/pipeline` | `Proxy` | `GET` | — | `{"repo":{...},"sync_train":{...},"open_prs":[{"index":14,"title":"...","author":"jay","branch":"feat/...","ci":{"tests":"pass","openapi":"breaking","cdct":"pass","timeout_budget":"pass","trivy_critical":0,"sbom":true},"mergeable":true,"sync_train_id":"TRAIN-18"}],"main_commits":[{"sha":"9876abc...","short_sha":"9876abc","message":"...","cosign_verified":true,"trivy_critical":0,"risk_score":24,"has_db_migration":false}],"envs":{"dev":{...},"stage":{...},"prod":{...}}}` |
| `/api/v1/repos/{o}/{r}/pulls/{index}/diff` | `Proxy` | `GET` | — | `{"index":14,"files":[{"path":"openapi.yaml","original":"...","modified":"...","language":"yaml"}]}` |
| `/api/v1/repos/{o}/{r}/pulls/{index}/merge` | `Proxy` | `POST` | `{"strategy":"squash","commit_message":"...","auto_deploy_dev":true}` (`strategy`: `squash` \| `merge` \| `rebase`) | `{"merged":true,"merge_sha":"9876abc...","ci_triggered":true}` |
| `/api/v1/repos/{o}/{r}/pulls/{index}/close` | `Proxy` | `POST` | `{"reason":"superseded"}` | `{"index":15,"state":"closed"}` |
| `/api/v1/repos/{o}/{r}/pulls/{index}/review` | `Proxy` | `POST` | `{"event":"APPROVED","body":"LGTM"}` (`APPROVED` \| `REQUEST_CHANGES` \| `COMMENT`) | `{"review_id":71,"event":"APPROVED"}` |
| `/api/v1/repos/{o}/{r}/commits/{sha}/preflight` | `Proxy` | `GET` | `?target_env=dev\|stage\|prod` | `{"sha":"9876abc...","target_env":"prod","image_digest":"sha256:...","cosign_verified":true,"trivy_critical":0,"risk_score":74,"canary_steps":[5,25,50,100],"has_db_migration":false,"lease_locked":false,"resource_version":"rv-49182","requires_hitl":true,"blocking_reasons":[]}` |
| `/api/v1/repos/{o}/{r}/commits/{sha}/promote` | `Proxy` | `POST` | `{"target_env":"prod","reason":"Verified in stage","resource_version":"rv-49182","confirm_migration_risk":false}` | On `dev`/`stage`: `{"status":"rolling","canary_id":"CAN-55","steps":[10,50,100]}` · On `prod`: `202 {"status":"hitl_pending","approval_id":"APR-881","expires_at":"...","resource_version":"rv-49182","risk_score":74,"canary_steps":[5,25,50,100],"cosign_verified":true,"db_migration_lock":false}` |
| `/api/v1/repos/{o}/{r}/commits/{sha}/rollback` | `Proxy` | `POST` | `{"target_env":"prod","reason":"5xx regression","resource_version":"rv-49182","confirm_migration_risk":false}` | `200`/`202` matching `promote` (always `202 hitl_pending` on `prod` or when `db_migration_lock: true`) |
| `/api/v1/repos/{o}/{r}/commits/{sha}/{revert\|cherry-pick\|tag}` | `Proxy` | `POST` | `revert`: `{"reason":"..."}` · `cherry-pick`: `{"target_branch":"release/1.2"}` · `tag`: `{"tag":"v1.2.4","message":"..."}` | `{"pr_index":23,"pr_url":"..."}` (or `{"tag":"v1.2.4"}`) |
| `/api/v1/repos/{o}/{r}/envs/{env}/canaries/{canary_id}/abort` | `Proxy` | `POST` | `{"reason":"elevated p99","resource_version":"rv-49182"}` | `dev`/`stage`: `200 {"status":"aborted","traffic_split":{"stable":100,"canary":0}}` · `prod`: `202 {"status":"hitl_pending","approval_id":"..."}` |
| `/api/v1/repos/{o}/{r}/envs/{env}/drift/reconcile` | `Proxy` | `POST` | `{"reason":"restore GitOps replicas=2","resource_version":"rv-49182"}` | `dev`/`stage`: `200 {"status":"reconciled"}` · `prod`: `202 {"status":"hitl_pending","approval_id":"..."}` |
| `/api/v1/repos/{o}/{r}/envs/{env}/finops/rightsize-pr` | `Proxy` | `POST` | `{}` | `201 {"pr_index":31,"pr_url":"https://gitea.<d>/admin/.../pulls/31","estimated_savings_pct":40}` |
| `/api/v1/sync-trains/{train_id}/{merge\|promote\|rollback}` | `Proxy` | `POST` | `{"target_env":"prod","strategy":"squash","reason":"...","confirm_migration_risk":false}` | `{"train_id":"TRAIN-18","topological_order":["java-inventory-svc","node-orders-svc","go-gateway-svc"],"status":"running\|hitl_pending","approval_id":"..."}` |
| `/api/v1/prompts` | `Proxy` | `POST` | `{"prompt":"Fix 500 error in python-ml-risk-svc","owner":"admin","repo":"python-ml-risk-svc","env":"dev"}` | `202 {"run_id":"RUN-77","intent":"code_change\|live_ops","stream_topic":"prompt.RUN-77"}` |
| `/api/v1/approvals/{id}/{approve\|reject}` | `Proxy` | `POST` | `{"resource_version":"rv-49182","reason":"Approved after stage verify","confirm_migration_risk":false}` | `{"approval_id":"APR-881","status":"approved\|rejected","executed_trace_id":"...","canary_id":"CAN-56"}` |
| `/api/v1/repos/{o}/{r}/logs/tail` | `BFF (prev=false) / Proxy (prev=true)` | `GET` | `?env=dev&pod=...&container=...&limit=200&previous=false&level=ERROR&regex=...` | `{"lines":[{"seq":5102,"ts":"...","level":"ERROR","pod":"...","container":"app","trace_id":"4a91c...","message":"...","dlp_redacted":true}],"last_seq":5102,"previous":false}` *(When `previous=true`, proxied to `adk-orchestrator` `ClusterReader` + Boundary #1 DLP)* |
| `/api/v1/repos/{o}/{r}/envs/{env}/profiler/snapshot` | `Proxy` | `POST` | `{"pod":"python-ml-risk-7d8c","duration_sec":5}` | `{"language":"python","source":"tracemalloc","pod":"python-ml-risk-7d8c","captured_at":"...","top_hotspots":[{"symbol":"scorer.py:88","metric":"42.1 MiB","pct":61.4}],"heap_used_bytes":71827456,"raw_summary":"..."}` *(canonical `source`: `pprof` \| `v8_heap` \| `actuator_threaddump` \| `tracemalloc`)* |
| `/api/v1/chaos/{env}/{owner}/{repo}` | `Proxy` | `POST` | `{"scenario":"http_500_burst","duration_sec":60,"register_eval":true}` | `202 {"chaos_id":"CH-19","eval_run_id":"EV-95"}` · **`403 CHAOS_FORBIDDEN_IN_PROD` if `env == "prod"`** |
| `/api/v1/incidents` & `/api/v1/incidents/{id}` | `Proxy` | `GET` | `?status=open&env=all&chaos_only=false` | `{"items":[{"id":"INC-402","env":"dev","severity":"critical","root_service":"python-ml-risk-svc","collapsed_victims":["node-orders-svc","go-gateway-svc"],"causal_edges":[...],"rag_matches":[...],"span_links":{"deploy":"...","incident":"..."},"fix_pr_index":22,"feedback":null}]}` |
| `/api/v1/incidents/{id}/feedback` | `Proxy` | `POST` | `{"verdict":"wrong","actual_root_service":"node-orders-svc","correction_note":"Upstream timeout too low"}` (`verdict`: `accurate` \| `wrong`) | `{"incident_id":"INC-402","verdict":"wrong","memory_updated":true,"eval_recalculated":true}` |
| `/api/v1/reports/{dora\|slo\|security\|finops\|ai-eval}` | `Proxy` | `GET` | `?range=30d&env=all&repo=all&format=json\|md` | Deterministic JSON payload (or `text/markdown` attachment with `Content-Disposition` when `format=md`) |
| `/api/v1/reports/postmortems` & `/postmortem/{id}` | `Proxy` | `GET` | `?range=30d&env=all&repo=all&format=json\|md` | `postmortems`: `{"items":[{"id":"PM-402","incident_id":"INC-402","repo":"python-ml-risk-svc","env":"dev","created_at":"..."}]}` · `postmortem/{id}`: full deterministic postmortem JSON/MD |
| `/api/v1/evals` | `Proxy` | `GET` | `?range=30d` | `{"gemini_spend":{"today_usd":4.2,"daily_cap_usd":10.0,"halted":false},"providers":{"lm_studio_qwen4":{...},"gemini":{...}},"runs":[...]}` |

---

### 6.3 UI Mapping of All 9 End-to-End User Flows

| Flow | Journey Summary | Exact UI Route & State Sequence |
| :--- | :--- | :--- |
| **Flow 1: First-Time Bootstrap** | Platform Engineer deploys observability + runs `cmd/bootstrap --domain=<d> --profile=lite\|ha`. | Opens `https://ui.<d>/` → `/api/v1/ui-config` resolves `<d>` → KV snapshot hydrates Self-Health Strip (all green) + 4 polyglot repos across `/dev`, `/stage`, `/prod` immediately. |
| **Flow 2: Create Blank / Add / Remove Repo** | Onboard blank or existing repo, configure write-only secrets, or safely detach/teardown. | `/` → **`+ Create Blank Repo`** (`blank_minimal` → `state="blank"`, alarms paused) OR **`+ Add Existing Repo`** (`auto_scaffold_pr: true`) → `/dev` **`Secrets & Config`** (write-only SHA-256 fingerprint) → `/` **`Remove`** (`Soft Detach` default vs `Full Teardown` queuing `prod` HITL). |
| **Flow 3: Dark Mode VS Code + Drag-and-Drop Release** | Edit code, trigger Kaniko/Trivy/Syft/Cosign CI, visually merge & promote with Canary. | `/code` (`openvscode-server` Dark Modern, zero K8s RBAC) → `/repos/{o}/{r}/pipeline` → drag PR → `main`/`dev` (**Preview & Merge Drawer** w/ `vs-dark` Monaco diff + Squash/Merge/Rebase) → auto-deploy `dev` (`Qwen 4`) & `stage` (`Gemini`) → drag `<sha>` → `prod` (**HITL Confirmation Drawer** w/ Cosign + Risk Score + DB Migration check) → live Gateway API Canary progress bar on `/prod`. |
| **Flow 4: Natural-Language Prompt-to-Change** | Plain-English code fix or live cluster operation via Dual-Mode Intent Router. | Global Prompt Bar → `POST /api/v1/prompts` → SSE `prompt.step` streams into Execution Drawer: **Code Intent** opens PR + inline Monaco diff + `"Edit in VS Code"`; **Live Ops Intent** executes on `dev`/`stage` (lease-locked) or queues `15m` HITL Approval on `prod`. |
| **Flow 5: Local Live Debugging (Telepresence)** | Route live `dev`/`stage` traffic to local macOS debugger without false drift alerts. | `/dev` or `/stage` → click **`Intercept Locally`** → copy header-scoped `telepresence intercept` CLI → `aiops_intercepts` KV pushes live magenta **`Intercepted → Local Machine`** pill on `/dev`/`/stage`; Drift stays green (`traffic-agent` ignored); `/prod` has zero Telepresence UI. |
| **Flow 6: Prod Incident → Causal RCA → HITL → Postmortem** | Cascade collapse, read-only ADK RCA, authenticated `prod` rollback, episodic memory. | `/prod` & `/incidents` receive SSE alert → 4 downstream alerts collapsed into 1 Root Incident + Causal Graph + Span Link (`T1→T2`) → `/repos/{o}/{r}/logs` (`Jump to Crash` + Profiler + RCA tab) → `/prod` HITL Banner (`Bearer` + `X-Operator-ID` + TTL + `resourceVersion`) → Approve Rollback (`T3`) → `/incidents` Human Feedback (`Accurate`/`Wrong + Note`) → `/reports` Postmortem export. |
| **Flow 7: Controlled Chaos & AI Eval Comparison** | Benchmark `LM Studio Qwen 4` vs `Google Gemini` against ground-truth faults. | `/dev` or `/stage` (**absent on `/prod`**) → **`Inject Chaos`** (`OOM`, `500 Burst`, `Latency`, `CrashLoop`, `Drift`) → watch `/logs` & SLO burn climb → inspect `/evals` side-by-side accuracy, MTTD, MTTR, false-positive rate, and Gemini USD spend cap. |
| **Flow 8: Executive Reports & External IDE MCP** | Export audit-ready reports and query SRE intelligence from external IDEs. | `/reports` → switch across 6 deterministic tabs → **`Export Markdown`** / **`Export JSON`**; or copy `https://ui.<d>/mcp` read-only Bearer endpoint for external IDE MCP clients. |
| **Flow 9: Polyglot A2A Contract Sync & Topological Train** | Synchronize breaking OpenAPI changes across `Go ↔ Node ↔ Java ↔ Python`. | Breaking PR on `java-inventory-svc/openapi.yaml` → `a2a-sync-agent` opens linked PRs in `node-orders-svc` & `go-gateway-svc` (`sync_train_id`) → `/pipeline` pins **A2A Sync Train Banner** (blocks single-repo merge) → operator reviews diffs & merges train → topological rollout (`Java → Node → Go`) tracked on `/` Graph & `/pipeline`, with reverse-topological rollback on failure. |

---

## 7. Accessibility, Modern Web Standards & Empty/Error/Loading States

### 7.1 Modern Web Platform Architecture (Grounded in Modern Web Guidance)

Frontend coding agents implementing `services/ui-dashboard/web/` MUST follow these modern native HTML/CSS/JS specifications rather than shipping heavy legacy overlay/focus-trap libraries:

1. **Native `<dialog>` for All Modals & Confirmation Drawers**:
   - Open with `dialog.showModal()` (or declarative `<button type="button" command="show-modal" commandfor="id">` with feature-detected `invokers-polyfill` when `!("commandForElement" in HTMLButtonElement.prototype)`).
   - **DO NOT** add redundant `role="dialog"`, `aria-modal="true"`, custom JS focus traps, or manual `inert` toggling on native modal `<dialog>` elements — the browser manages modality, top layer, `Esc`, and focus return natively.
   - **Prevent Background Page Scroll Properly**: Never lock scrolling via `overflow: hidden` or `position: fixed` on `<html>`/`<body>`. Apply:
     ```css
     dialog:modal { overscroll-behavior: contain; }
     dialog::backdrop { overflow: hidden; overscroll-behavior: contain; }
     ```
   - **Dismissal Policy**: Use `closedby="any"` (with `pointerdown`/`pointerup` outside-bounds fallback when `!("closedBy" in HTMLDialogElement.prototype)`) for non-destructive modals (`Cmd+K`, Telepresence info). Use `closedby="none"` + a `cancel` event guard for dirty forms (Write-Only Secrets, HITL Approval, Create Repo).
   - **Destructive Focus Safety**: Always place `autofocus` on the **safe `Cancel` button** inside destructive modals (`Remove Repo Full Teardown`, `Abort Canary`, `Prod Rollback`). Reset `dialog.returnValue = ''` inside every `close` listener to prevent stale return values.
   - **Top-Layer Entry/Exit Animation**: Use `@starting-style` + `transition-behavior: allow-discrete` (as a separate property, NOT in the `transition` shorthand) + `overlay` property, gated inside `@media (prefers-reduced-motion: no-preference)` with a `data-closing` + `getAnimations()` exit fallback for browsers lacking discrete `display`/`overlay` transitions.
2. **Native Popover API & CSS Anchor Positioning for Action Menus & Blocked-Drop Tooltips**:
   - Card `...` action menus and Drag-and-Drop blocked tooltips use `[popover="auto"]` (with feature-detected `@oddbird/popover-polyfill` when `!Object.hasOwn(HTMLElement.prototype, "popover")`, styling via `[popover]:is(:popover-open, .\:popover-open)`).
   - Position dropdowns declaratively with `position-area: block-end span-inline-end; position-try-fallbacks: flip-block, flip-inline, flip-block flip-inline;` gated inside `@supports (position-area: block-end)` so unsupported browsers gracefully retain default viewport-centered placement.
   - **ARIA Distinction**: Plain button-groups inside popovers MUST NOT apply `role="menu"` / `aria-haspopup="menu"` unless full roving arrow-key menu keyboard handling is implemented.
3. **Accessible Responsive Data Tables**:
   - Wrap every report/eval/secrets table in `<div tabindex="0" role="region" aria-labelledby="<caption-id>" class="table-wrapper">` with `container-type: inline-size`, sticky `<thead>` + sticky row `<th scope="row">`, and `@container (width < 600px)` stacked card transformation with injected `::before` labels.
4. **DOM XSS Sanitization & Security**:
   - Always render untrusted text (log lines, commit messages, PR titles, correction notes) via `textContent` / framework auto-escaping.
   - Where rich markdown/HTML rendering is required (Postmortems, ADK RCA summaries), sanitize via native `element.setHTML()` with a strict allowlist configuration, dynamically lazy-importing `DOMPurify` (`ALLOW_ARIA_ATTR: false, ALLOW_DATA_ATTR: false, KEEP_CONTENT: false`) ONLY when `!("setHTML" in Element.prototype)`.

### 7.2 Complete Keyboard Navigation & Shortcut Map

| Shortcut | Scope | Action |
| :--- | :--- | :--- |
| `Cmd+K` / `Ctrl+K` | Global | Toggle Command Palette (`<dialog>`) |
| `/` | Global (outside inputs) | Focus Global Prompt-to-Change Bar (or filter search on `/logs`) |
| `g` then `h` | Global | Navigate to `/` Overview |
| `g` then `d` / `s` / `p` | Global | Navigate to `/dev`, `/stage`, or `/prod` |
| `g` then `i` / `r` / `e` | Global | Navigate to `/incidents`, `/reports`, or `/evals` |
| `g` then `c` / `g` | Global | Navigate to `/code` or `/grafana` |
| `Space` / `Enter` | Pipeline Board Card | Open card action menu / initiate keyboard move between swimlanes (`←`/`→` target lane, `Enter` opens Confirmation Drawer, `Esc` cancels) |
| `p` | `/logs` (outside inputs) | Toggle Pause / Resume Auto-Scroll |
| `Esc` | Any `<dialog>` / `[popover]` | Close topmost overlay (respecting unsaved-changes guard) and restore focus to trigger |

- **Target Size (WCAG 2.5.8)**: Every interactive button, chip, and icon control enforces `min-block-size: 28px; min-inline-size: 28px;` (`>= 40px` on `@media (pointer: coarse)`).

### 7.3 Centralized ARIA Live Region Architecture

Mount **exactly two** visually-hidden live regions as direct children of `<body>` (outside `<main>` so they are NEVER silenced when a modal `<dialog>` marks `<main>` inert!):

```html
<!-- Mounted at document root; never placed inside inert subtrees -->
<div id="a11y-announcer-polite" class="visually-hidden" aria-live="polite" aria-atomic="true"></div>
<div id="a11y-announcer-assertive" class="visually-hidden" aria-live="assertive" aria-atomic="true"></div>
```

| Event Class | Live Region | Debounce / Policy | Example Announcement |
| :--- | :---: | :--- | :--- |
| **Dead-Man's Switch (>30s stale)** | `assertive` | Immediate (once per transition) | `"Alert: Control plane orchestrator unreachable for 32 seconds. Mutations paused."` |
| **New `prod` Critical Incident / HITL Queued** | `assertive` | Immediate | `"Production approval required: Promote java-inventory-svc 9876abc. Expires in 15 minutes."` |
| **Drag-and-Drop Blocked Gate** | `assertive` | Immediate on invalid hover/drop | `"Drop blocked on prod: Cosign signature verification failed."` |
| **Drag-and-Drop Pick Up / Valid Target / Complete** | `polite` | Immediate | `"Picked up commit 9876abc. Dropped on stage; Confirmation Drawer opened."` |
| **Canary Step Change / Clipboard Copy / Feedback Saved** | `polite` | Coalesced (`300ms`) | `"node-orders-svc stage canary advanced to 50 percent."` |
| **High-Frequency Log Lines & Loading Spinners** | `off` (NEVER live region!) | Use `<progress>` / `aria-busy="true"` instead | Prevents screen-reader speech queue flooding during active incidents |

### 7.4 Empty, Error, Loading & Degraded States Matrix

| State | Affected Routes | Visual Treatment & Recovery Action |
| :--- | :--- | :--- |
| **Blank Repo (`state="blank"`)** | `/`, `/dev`, `/stage`, `/prod`, `/pipeline`, `/logs` | Neutral slate card (`○ Blank`), SLO/Prober/Drift gauges explicitly show `Paused (Zero False Alarms)`. `blank_minimal` enables **`Open in VS Code`** + **`Prompt to Scaffold`**; `blank_empty` adds inline Git init/first-commit hint. |
| **Detached Repo (`state="detached"`)** | `/`, Env Pages (hidden by default unless `Detached` filter selected) | Muted card (`⊘ Detached`) noting webhook & watchers removed, live workloads preserved (if Soft Detach), with **`Re-Add to AIOps`** CTA. |
| **Orchestrator Unreachable (Dead-Man's Switch)** | Global Banner (all routes) | Full-width crimson `role="alert"` banner with exact stale duration & last-seen UTC timestamp; mutations disabled with explanatory tooltip; KV read state remains visible; automatic clear upon next valid heartbeat. |
| **SSE Disconnected / Reconnecting** | Top Bar Connection Pill | Amber pill `"Reconnecting in 4s..."` with manual **`Reconnect Now`** button; switches to `"Resyncing Snapshot..."` if server sends `resync_required`. |
| **HITL Approval Expired (`410 Gone`) or Stale RV (`409`)** | `/prod`, `/pipeline` | Inline error callout inside banner/drawer showing exact cause (`TTL expired` or `resourceVersion mismatch`) + **`Refresh State`** / **`Re-trigger Action`** CTA. Never silently retries a `prod` mutation. |
| **Untrusted Self-Signed CA Cert in Iframe** | `/code`, `/grafana` | After 6s load timeout/error, shows actionable card with **`Open Direct URL`** (`https://code.<d>` / `https://grafana.<d>`) and instructions for trusting the bootstrapper's `ca.crt`. |
| **Grafana First-Visit Login / Unauthenticated Iframe** | `/grafana` | Non-blocking **`Grafana Login Help`** popover displays admin credential retrieval (`kubectl -n observability get secret grafana-admin-secret -o jsonpath='{.data.admin-password}' \| base64 -d`) + `"Open Grafana Login in New Tab"` button if browser cookie policies block initial iframe sign-in (`GF_SECURITY_COOKIE_SAMESITE=none; Secure` preserves session once signed in). |
| **LM Studio Offline (`dev`) or Gemini Daily Cap Reached (`429`)** | Prompt Bar, `/evals`, `/incidents` | Non-blocking warning banner naming the affected provider (`dev: LM Studio unreachable at host.docker.internal:1234` OR `Gemini daily USD cap reached — escalated to human SRE`). Deterministic controls (Drag-and-Drop, Logs, Rollbacks, Reports) remain 100% operational. |
| **Initial Snapshot Loading** | All routes | Fixed-height dark skeleton cards (`--bg-surface-2` shimmer disabled under `prefers-reduced-motion: reduce`) + `<progress aria-label="Loading cluster snapshot">` to guarantee zero Cumulative Layout Shift (CLS = 0). |
| **Zero Open Incidents / Zero Active Canaries** | `/incidents`, `/dev`, `/stage`, `/prod` | Clean emerald empty-state card (`"All systems nominal — 0 open incidents"`) with contextual shortcut (`"Run Controlled Chaos in /dev"` or `"View Past Postmortems"`). |

### 7.5 Frontend Coding Agent Acceptance & Verification Checklist

Before marking `services/ui-dashboard` Phase 3 complete, automated tests (`make test` + browser accessibility checks) MUST verify:
1. **Zero Hardcoded Domains**: Grep `services/ui-dashboard/web/` confirms zero hardcoded `demo.test` literals; overriding `AIOPS_BASE_DOMAIN=ops.internal` dynamically updates all links, iframe `src` URLs, and CSP headers.
2. **Strict `/prod` DOM Isolation Test**: Rendering `/prod` asserts zero occurrences of `"Inject Chaos"`, `"Intercept Locally"`, or Telepresence intercept badges in the DOM.
3. **Never Silent `prod` Mutation Test**: Dragging/dropping a commit onto the `prod` lane opens `<dialog>` and issues zero `POST .../promote` or `POST .../rollback` requests until the operator submits the authenticated HITL form.
4. **Write-Only Secrets Test**: Rendering the Secrets modal with mocked API responses confirms no plaintext secret field exists in DOM or Redux/store state, and password inputs clear after submit.
5. **Independent Dead-Man's Switch Test**: Stopping `adk-orchestrator` heartbeat for `> 30s` causes `ui-dashboard` to emit `deadman_state: unreachable` and mount the `role="alert"` banner while continuing to serve KV snapshot reads.
6. **WCAG 2.1 AA & Keyboard Audit**: Zero `axe-core` critical/serious violations across all 11 routes; full end-to-end PR merge, commit promotion, and HITL approval completable using keyboard alone (`Tab`, `Enter`, `Space`, `Esc`, `Cmd+K`).
