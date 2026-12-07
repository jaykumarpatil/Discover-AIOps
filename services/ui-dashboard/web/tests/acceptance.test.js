import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import axe from 'axe-core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { bootApp } from '../src/main.js';
import { setUiConfig, GRAFANA_DASHBOARDS } from '../src/lib/config.js';
import { store } from '../src/lib/store.js';
import { router } from '../src/lib/router.js';
import { openSecretsModal } from '../src/components/secrets-modal.js';
import { openAuthSessionDialog } from '../src/components/shell.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, '..');

function buildMockSnapshot(nowUnix = Math.floor(Date.now() / 1000)) {
  return {
    head_seq: 9421,
    deadman: {
      status: 'healthy',
      last_beat_unix: nowUnix - 3,
      stale_seconds: 3,
    },
    health: {
      'adk-orchestrator': { status: 'healthy', detail: '2/2 HPA', last_beat_unix: nowUnix - 3, stale_seconds: 3 },
      'a2a-sync-agent': { status: 'healthy', detail: '2/2', last_beat_unix: nowUnix - 2 },
      'incident-engine': { status: 'healthy', detail: '3/20 lag:0', last_beat_unix: nowUnix - 2 },
      nats_raft: { status: 'healthy', detail: '3/3 quorum' },
      storage_status: { status: 'healthy', detail: 'Postgres+pgvector HA' },
      backup_status: { status: 'healthy', detail: '2h ago' },
      tls_expiry: { status: 'healthy', detail: '312d left' },
    },
    repos: [
      { owner: 'admin', repo: 'go-gateway-svc', language: 'go', state: 'active' },
      { owner: 'admin', repo: 'node-orders-svc', language: 'node', state: 'active' },
      { owner: 'admin', repo: 'java-inventory-svc', language: 'java', state: 'active', has_db_migration: true },
      { owner: 'admin', repo: 'python-ml-risk-svc', language: 'python', state: 'active' },
      { owner: 'admin', repo: 'billing-worker', language: '', state: 'blank', init_mode: 'blank_minimal' },
    ],
    deployments: {
      'dev.admin.java-inventory-svc': { sha: '9876abc111', pods_ready: '2/2', resource_version: 'rv-49180' },
      'stage.admin.java-inventory-svc': { sha: '9876abc111', pods_ready: '2/2', resource_version: 'rv-49181' },
      'prod.admin.java-inventory-svc': { sha: '5541a90111', pods_ready: '3/3', resource_version: 'rv-49182' },
      'dev.admin.node-orders-svc': { sha: 'd4e5f6a111', pods_ready: '2/2', resource_version: 'rv-1200' },
      'stage.admin.node-orders-svc': { sha: 'd4e5f6a111', pods_ready: '2/2', resource_version: 'rv-1201' },
      'prod.admin.node-orders-svc': { sha: 'd4e5f6a111', pods_ready: '3/3', resource_version: 'rv-1202' },
    },
    canaries: {
      'stage.admin.node-orders-svc': { canary_id: 'CAN-55', canary_sha: 'b901c22', canary_weight: 50 },
    },
    drift: {
      'prod.admin.java-inventory-svc': { drifted: true, summary: 'Replicas 2->3' },
    },
    intercepts: {
      'dev.admin.node-orders-svc': { active: true, operator: 'jay' },
      'stage.admin.node-orders-svc': { active: true, operator: 'jay' },
      // Even if a rogue KV record existed for prod, /prod DOM MUST still exclude it
      'prod.admin.node-orders-svc': { active: true, operator: 'rogue' },
    },
    approvals: [
      {
        approval_id: 'APR-881',
        action: 'PROD PROMOTE',
        owner: 'admin',
        repo: 'java-inventory-svc',
        cosign_verified: true,
        trivy_critical: 0,
        risk_score: 74,
        db_migration_lock: false,
        resource_version: 'rv-49182',
        expires_at: new Date(Date.now() + 14 * 60 * 1000).toISOString(),
      },
    ],
    sync_trains: [
      {
        train_id: 'TRAIN-18',
        source_repo: 'java-inventory-svc',
        repos: ['java-inventory-svc', 'node-orders-svc', 'go-gateway-svc'],
        status: 'open',
        summary: 'Breaking OpenAPI Change Detected in java-inventory-svc',
        diff_summary: '/reserve response renamed stock_qty -> available_units',
        topological_order: ['java-inventory-svc', 'node-orders-svc', 'go-gateway-svc'],
        linked_prs: [
          { repo: 'java-inventory-svc', pr_index: 14, ci: 'pass' },
          { repo: 'node-orders-svc', pr_index: 29, ci: 'pass' },
          { repo: 'go-gateway-svc', pr_index: 11, ci: 'pass' },
        ],
      },
    ],
    open_incidents: [
      {
        id: 'INC-402',
        env: 'dev',
        status: 'open',
        severity: 'critical',
        owner: 'admin',
        root_service: 'python-ml-risk-svc',
        collapsed_victims: ['node-orders-svc', 'go-gateway-svc'],
        chaos_scenario: 'http_500_burst',
        span_links: { deploy: 'T1-7788ef0', incident: 'T2-inc402', rollback: 'T3-pending' },
        rag_matches: [{ id: 'PM-112', title: 'Empty feature guard missing', score: 0.91 }],
      },
    ],
    workspace_sync: {
      'admin.node-orders-svc': { status: 'synced', sha: 'd4e5f6a' },
    },
    leases: {},
  };
}

function setupDocumentShell(domain = 'ops.internal') {
  document.documentElement.lang = 'en';
  document.head.innerHTML = `<title>AIOps Console</title><script id="aiops-config" type="application/json">${JSON.stringify({
    base_domain: domain,
    profile: 'ha',
  })}</script>`;
  document.body.innerHTML = `
    <a href="#page-heading" class="skip-link">Skip to main content</a>
    <div id="a11y-announcer-polite" class="visually-hidden" aria-live="polite" aria-atomic="true"></div>
    <div id="a11y-announcer-assertive" class="visually-hidden" aria-live="assertive" aria-atomic="true"></div>
    <div id="app"></div>
  `;
}

function makeMockFetch({ domain = 'ops.internal', snapshot = buildMockSnapshot(), calls = [] } = {}) {
  return vi.fn(async (url, opts = {}) => {
    const method = (opts.method || 'GET').toUpperCase();
    const parsedBody = opts.body ? JSON.parse(opts.body) : null;
    calls.push({ url: String(url), method, body: parsedBody });

    const jsonRes = (data, status = 200) => ({
      ok: status >= 200 && status < 300,
      status,
      headers: { get: () => 'application/json' },
      json: async () => data,
      text: async () => JSON.stringify(data),
    });

    const u = String(url);
    if (u.startsWith('/api/v1/ui-config')) {
      return jsonRes({
        base_domain: domain,
        profile: 'ha',
        gitea_url: `https://gitea.${domain}`,
        code_url: `https://code.${domain}`,
        grafana_url: `https://grafana.${domain}`,
        env_urls: {
          dev: `https://dev.${domain}`,
          stage: `https://stage.${domain}`,
          prod: `https://prod.${domain}`,
        },
      });
    }
    if (u.startsWith('/api/v1/state/snapshot')) return jsonRes(snapshot);
    if (u.startsWith('/api/v1/auth/session')) {
      if (method === 'DELETE') return { ok: true, status: 204, headers: { get: () => '' } };
      return jsonRes({ authenticated: true, operator_id: parsedBody?.operator_id || 'jay' });
    }
    if (u.startsWith('/api/v1/topology')) {
      return jsonRes({
        env: 'dev',
        nodes: [{ owner: 'admin', repo: 'go-gateway-svc', language: 'go', sha: 'a1b2c3d', contract_violations: 0, netpol_synced: true }],
        edges: [{ from: 'go-gateway-svc', to: 'node-orders-svc', rps: 42.1, p99_ms: 18, timeout_budget_ok: true, netpol_allowed: true }],
      });
    }
    if (u.includes('/pipeline')) {
      return jsonRes({
        repo: { owner: 'admin', repo: 'java-inventory-svc', state: 'active' },
        sync_train: snapshot.sync_trains[0],
        open_prs: [
          {
            index: 14,
            title: 'Rename stock_qty field',
            author: 'jay',
            branch: 'feat/train-18',
            mergeable: true,
            sync_train_id: 'TRAIN-18',
            ci: { tests: 'pass', cdct: 'pass', timeout_budget: 'pass', trivy_critical: 0, sbom: true },
          },
        ],
        main_commits: [
          {
            sha: '9876abc111',
            short_sha: '9876abc',
            message: 'Fix JVM pool & add migration',
            cosign_verified: true,
            trivy_critical: 0,
            risk_score: 74,
            has_db_migration: true,
            resource_version: 'rv-49182',
          },
        ],
        envs: {
          dev: { sha: '9876abc111' },
          stage: { sha: '9876abc111' },
          prod: { sha: '5541a90111' },
        },
      });
    }
    if (u.includes('/preflight')) {
      return jsonRes({
        sha: '9876abc111',
        target_env: 'prod',
        image_digest: 'sha256:9876abc111deadbeef',
        cosign_verified: true,
        trivy_critical: 0,
        risk_score: 74,
        canary_steps: [5, 25, 50, 100],
        has_db_migration: true,
        lease_locked: false,
        resource_version: 'rv-49182',
        requires_hitl: true,
        blocking_reasons: [],
      });
    }
    if (u.includes('/promote')) {
      return jsonRes(
        {
          status: 'hitl_pending',
          approval_id: 'APR-899',
          resource_version: 'rv-49182',
        },
        202
      );
    }
    if (u.includes('/secrets')) {
      if (method === 'GET') {
        return jsonRes({
          env: u.includes('/prod/') ? 'prod' : 'dev',
          secret_name: 'app-secrets-node-orders-svc',
          items: [
            {
              key: 'STRIPE_KEY',
              sha256_prefix: 'sha256:9f84c2e1',
              updated_at: '2026-12-07T16:00:00Z',
              updated_by: 'jay',
              // Deliberate rogue field to prove UI strips plaintext even if misconfigured backend sent it
              value: 'sk_live_SHOULD_NEVER_RENDER',
            },
          ],
        });
      }
      if (method === 'PUT') {
        if (u.includes('/prod/')) {
          return jsonRes(
            {
              status: 'hitl_pending',
              approval_id: 'APR-891',
              staged_secret_name: 'app-secrets-node-orders-svc-pending-APR-891',
              expires_at: '2026-12-07T16:50:00Z',
              resource_version: 'rv-49201',
            },
            202
          );
        }
        return jsonRes({
          status: 'applied',
          items: [{ key: 'STRIPE_KEY', sha256_prefix: 'sha256:4a11b09c', updated_at: '2026-12-07T16:38:00Z', updated_by: 'jay' }],
        });
      }
    }
    if (u.includes('/config')) return jsonRes({ entries: { LOG_LEVEL: 'info' } });
    if (u.includes('/logs/tail')) {
      const isPrev = u.includes('previous=true');
      return jsonRes({
        previous: isPrev,
        last_seq: 5102,
        lines: isPrev
          ? [
              {
                seq: 5100,
                ts: '2026-12-07T16:11:04.125Z',
                level: 'FATAL',
                message: 'ZeroDivisionError: division by zero in scorer.py:88 token=[REDACTED:SECRET]',
              },
            ]
          : [
              {
                seq: 5102,
                ts: '2026-12-07T16:11:04.118Z',
                level: 'WARN',
                trace_id: '4a91c1234567',
                message: 'auth_hdr=[REDACTED:SECRET] email=[REDACTED:PII:EMAIL]',
              },
            ],
      });
    }
    if (u.includes('/profiler/snapshot')) {
      return jsonRes({
        language: 'python',
        source: 'tracemalloc',
        pod: 'python-ml-risk-7d8c',
        captured_at: '2026-12-07T16:12:00Z',
        top_hotspots: [{ symbol: 'scorer.py:88', metric: '42.1 MiB', pct: 61.4 }],
        heap_used_bytes: 71827456,
        raw_summary: 'Top alloc scorer.py:88 [REDACTED:SECRET]',
      });
    }
    if (u.startsWith('/api/v1/incidents') && u.endsWith('/feedback')) {
      return jsonRes({ incident_id: 'INC-402', verdict: parsedBody?.verdict || 'accurate', memory_updated: true, eval_recalculated: true });
    }
    if (u.startsWith('/api/v1/incidents')) return jsonRes({ items: snapshot.open_incidents });
    if (u.startsWith('/api/v1/reports/')) {
      if (u.includes('/finops')) {
        return jsonRes({ items: [{ owner: 'admin', repo: 'node-orders-svc', env: 'stage', p95_mem: '140Mi / 512Mi', idle_waste_pct: '58%' }] });
      }
      if (u.includes('/postmortems')) {
        return jsonRes({ items: [{ id: 'PM-402', incident_id: 'INC-402', repo: 'python-ml-risk-svc', env: 'dev', created_at: '2026-12-07' }] });
      }
      return jsonRes({ items: [{ repo: 'go-gateway-svc', env: 'prod', deploys: 14, lead_time: '21m', cfr: '0.0%', mttr: '—', last_sha: '8f12e01' }] });
    }
    if (u.startsWith('/api/v1/evals')) {
      return jsonRes({
        gemini_spend: { today_usd: 4.2, daily_cap_usd: 10.0, halted: false },
        providers: {
          lm_studio_qwen4: { rca_accuracy_pct: 86.4, correct: 19, total: 22, false_positive_pct: 6.2, median_mttd: '14s', median_mttr: '2m 18s', avg_tool_calls: 4.1, avg_turns: 3.2, total_tokens: '1.8M', est_cost_usd: 0 },
          gemini: { rca_accuracy_pct: 95.8, correct: 23, total: 24, false_positive_pct: 1.8, median_mttd: '11s', median_mttr: '1m 42s', avg_tool_calls: 3.6, avg_turns: 2.8, total_tokens: '920K', est_cost_usd: 4.2 },
        },
        runs: [{ id: 'EV-94', scenario: 'Python 500 Cascade', provider: 'LM Studio / Qwen 4', ground_truth: 'python-ml-risk-svc', predicted: 'python-ml-risk-svc', match: true, cost_usd: 0 }],
      });
    }
    return jsonRes({});
  });
}

function collectFiles(dir, out = []) {
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === 'node_modules' || entry.name === '.git') continue;
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) collectFiles(full, out);
    else out.push(full);
  }
  return out;
}

describe('Discover-AIOps Frontend Acceptance Tests (02-ui-ux-spec.md §7.5)', () => {
  let activeShell = null;

  beforeEach(() => {
    window.history.replaceState({}, '', '/');
    localStorage.clear();
    sessionStorage.clear();
    store.reset();
  });

  afterEach(() => {
    activeShell?.destroy?.();
    activeShell = null;
    router.stop();
    store.stopDeadmanWatcher();
    store.stopSSE();
    vi.restoreAllMocks();
  });

  // =========================================================================
  // ACCEPTANCE TEST 1: Zero Hardcoded Domains + Dynamic AIOPS_BASE_DOMAIN
  // =========================================================================
  it('Test 1: contains zero hardcoded default domain literals across web/ source and dist/, and dynamically resolves ops.internal', async () => {
    const forbiddenLiteral = ['demo', 'test'].join('.');
    const files = collectFiles(WEB_ROOT);
    const offenders = [];
    for (const file of files) {
      const content = fs.readFileSync(file, 'utf8');
      if (content.includes(forbiddenLiteral)) {
        offenders.push(path.relative(WEB_ROOT, file));
      }
    }
    expect(offenders).toEqual([]);

    // Verify dynamic AIOPS_BASE_DOMAIN=ops.internal updates links & iframes
    setupDocumentShell('ops.internal');
    const snapshot = buildMockSnapshot();
    globalThis.fetch = makeMockFetch({ domain: 'ops.internal', snapshot });
    const app = await bootApp({ connectLive: false });
    activeShell = app.shell;
    store.applySnapshot(snapshot);

    expect(document.querySelector('[data-testid="topbar-domain"]').textContent).toContain('ops.internal');
    const envLink = Array.from(document.querySelectorAll('a')).find((a) => a.href.includes('dev.ops.internal/go-gateway-svc/'));
    expect(envLink).toBeTruthy();

    // Check /code iframe dynamically targets https://code.ops.internal
    router.navigate('/code?repo=admin/node-orders-svc');
    const codeIframe = document.querySelector('iframe');
    expect(codeIframe?.src).toContain('https://code.ops.internal/');

    // Check /grafana iframe dynamically targets https://grafana.ops.internal & has all 4 exact UIDs
    router.navigate('/grafana');
    const grafIframe = document.querySelector('iframe');
    expect(grafIframe?.src).toContain('https://grafana.ops.internal/d/aiops-rollout-progress');
    const uidTabs = Array.from(document.querySelectorAll('[data-grafana-uid]')).map((el) => el.getAttribute('data-grafana-uid'));
    expect(uidTabs).toEqual(GRAFANA_DASHBOARDS.map((d) => d.uid));
    expect(uidTabs).toEqual([
      'aiops-rollout-progress',
      'aiops-loki-logs',
      'aiops-network-traffic',
      'aiops-contract-health',
    ]);
  });

  // =========================================================================
  // ACCEPTANCE TEST 2: Strict /prod DOM Isolation (ZERO Chaos / Telepresence)
  // =========================================================================
  it('Test 2: strictly excludes all Chaos and Telepresence components from /prod DOM while mounting them on /dev and /stage', async () => {
    setupDocumentShell('ops.internal');
    const snapshot = buildMockSnapshot();
    globalThis.fetch = makeMockFetch({ domain: 'ops.internal', snapshot });
    const app = await bootApp({ connectLive: false });
    activeShell = app.shell;
    store.applySnapshot(snapshot);

    // /dev MUST have Chaos & Telepresence
    router.navigate('/dev');
    const devText = document.getElementById('main-content').textContent;
    expect(devText).toContain('Inject Chaos');
    expect(devText).toContain('Intercept Locally');
    expect(devText).toContain('Intercepted → Local');

    // /stage MUST have Chaos, Telepresence, and Promote to Prod
    router.navigate('/stage');
    const stageText = document.getElementById('main-content').textContent;
    expect(stageText).toContain('Inject Chaos');
    expect(stageText).toContain('Intercept Locally');
    expect(stageText).toContain('Promote');

    // /prod MUST have ZERO Chaos and ZERO Telepresence in DOM
    router.navigate('/prod');
    const prodMain = document.getElementById('main-content');
    const prodText = prodMain.textContent;
    expect(prodText).not.toMatch(/Inject Chaos/i);
    expect(prodText).not.toMatch(/Intercept Locally/i);
    expect(prodText).not.toMatch(/Telepresence/i);
    expect(prodText).not.toMatch(/Intercepted/i);
    expect(prodMain.querySelectorAll('[data-nonprod-control]').length).toBe(0);
    // And /prod DOES show HITL Approval Queue
    expect(prodText).toContain('APR-881');
  });

  // =========================================================================
  // ACCEPTANCE TEST 3: Never Silent prod Mutation
  // =========================================================================
  it('Test 3: dropping or keyboard-moving a commit onto prod opens HITL <dialog> and fires ZERO mutations until explicitly confirmed', async () => {
    setupDocumentShell('ops.internal');
    const calls = [];
    const snapshot = buildMockSnapshot();
    globalThis.fetch = makeMockFetch({ domain: 'ops.internal', snapshot, calls });
    const app = await bootApp({ connectLive: false });
    activeShell = app.shell;
    store.applySnapshot(snapshot);

    router.navigate('/repos/admin/java-inventory-svc/pipeline');
    await new Promise((r) => setTimeout(r, 20));

    // Verify 5 swimlanes & A2A Sync Train Banner
    expect(document.querySelectorAll('.swimlane').length).toBe(5);
    expect(document.querySelector('[data-testid="a2a-sync-train-banner"]').textContent).toContain('TRAIN-18');

    // Simulate drag & drop of main commit 9876abc onto prod swimlane
    const commitCard = document.querySelector('[data-commit-sha="9876abc111"]');
    const prodLane = document.querySelector('.swimlane[data-lane="prod"]');
    expect(commitCard).toBeTruthy();
    expect(prodLane).toBeTruthy();

    commitCard.dispatchEvent(new Event('dragstart', { bubbles: true }));
    prodLane.dispatchEvent(new Event('dragover', { bubbles: true, cancelable: true }));
    prodLane.dispatchEvent(new Event('drop', { bubbles: true, cancelable: true }));
    await new Promise((r) => setTimeout(r, 20));

    // Native <dialog> MUST be open
    const dialog = document.getElementById('promotion-confirm-dialog');
    expect(dialog).toBeTruthy();
    expect(dialog.hasAttribute('open')).toBe(true);

    // ZERO POST/PUT/DELETE requests fired on drop!
    const mutatingCallsBefore = calls.filter((c) => ['POST', 'PUT', 'DELETE'].includes(c.method));
    expect(mutatingCallsBefore).toEqual([]);

    // Preflight GET was called and revealed DB migration lock checkbox
    expect(calls.some((c) => c.method === 'GET' && c.url.includes('/preflight?target_env=prod'))).toBe(true);
    const migCheck = dialog.querySelector('#promo-confirm-migration');
    expect(migCheck.checked).toBe(false);

    // Attempt submit without checking confirm_migration_risk -> still zero POST!
    dialog.querySelector('#promo-reason').value = 'Promoting after stage verification';
    dialog.querySelector('#promotion-confirm-form').dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await new Promise((r) => setTimeout(r, 10));
    expect(calls.filter((c) => c.method === 'POST')).toEqual([]);

    // Check migration acknowledgement and explicitly submit -> NOW fires POST /promote
    migCheck.checked = true;
    dialog.querySelector('#promotion-confirm-form').dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await new Promise((r) => setTimeout(r, 20));

    const promoteCall = calls.find((c) => c.method === 'POST' && c.url.includes('/promote'));
    expect(promoteCall).toBeTruthy();
    expect(promoteCall.body.target_env).toBe('prod');
    expect(promoteCall.body.confirm_migration_risk).toBe(true);
    expect(promoteCall.body.reason).toBe('Promoting after stage verification');
  });

  // =========================================================================
  // ACCEPTANCE TEST 4: Write-Only Secrets (Never Plaintext, Inputs Cleared)
  // =========================================================================
  it('Test 4: write-only secrets never render or persist plaintext and immediately clear password inputs on 200/202', async () => {
    setupDocumentShell('ops.internal');
    const calls = [];
    const snapshot = buildMockSnapshot();
    globalThis.fetch = makeMockFetch({ domain: 'ops.internal', snapshot, calls });
    setUiConfig({ base_domain: 'ops.internal' });

    // Open Write-Only Secrets Modal for prod
    const { dialog } = openSecretsModal({ owner: 'admin', repo: 'node-orders-svc', env: 'prod', readOnly: false });
    await new Promise((r) => setTimeout(r, 20));

    // Confirm metadata fingerprint renders, but rogue plaintext value is NEVER in DOM or store or storage
    expect(dialog.textContent).toContain('STRIPE_KEY');
    expect(dialog.textContent).toContain('sha256:9f84c2e1');
    expect(dialog.textContent).not.toContain('sk_live_SHOULD_NEVER_RENDER');
    expect(JSON.stringify(store.getState())).not.toContain('sk_live_SHOULD_NEVER_RENDER');
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);

    // Fill password input and submit PUT /secrets -> prod 202 HITL Pending
    const keyInput = dialog.querySelector('#secret-key-input');
    const valInput = dialog.querySelector('#secret-value-input');
    const reasonInput = dialog.querySelector('#secret-reason-input');

    expect(valInput.getAttribute('type')).toBe('password');
    expect(valInput.getAttribute('autocomplete')).toBe('off');

    const secretInputVal = 'super_secret_prod_token_999';
    keyInput.value = 'STRIPE_KEY';
    valInput.value = secretInputVal;
    reasonInput.value = 'Quarterly rotation';

    dialog.querySelector('form').dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await new Promise((r) => setTimeout(r, 25));

    // Verify PUT payload sent properly
    const putCall = calls.find((c) => c.method === 'PUT' && c.url.includes('/secrets'));
    expect(putCall).toBeTruthy();
    expect(putCall.body.reason).toBe('Quarterly rotation');

    // Verify password input is cleared immediately after 202 and plaintext does NOT exist in DOM or storage
    const freshValInput = dialog.querySelector('#secret-value-input');
    expect(freshValInput.value).toBe('');
    expect(dialog.textContent).not.toContain(secretInputVal);
    expect(JSON.stringify(store.getState())).not.toContain(secretInputVal);
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);

    // Verify prod HITL Pending Approval banner is shown
    const hitlBanner = dialog.querySelector('[data-testid="prod-secrets-hitl-banner"]');
    expect(hitlBanner).toBeTruthy();
    expect(hitlBanner.textContent).toContain('APR-891');
    dialog.remove();
  });

  // =========================================================================
  // ACCEPTANCE TEST 5: Independent Dead-Man's Switch (>30s Stale Heartbeat)
  // =========================================================================
  it('Test 5: Dead-Man Switch triggers crimson role="alert" banner at heartbeat age > 30s while keeping KV views live', async () => {
    setupDocumentShell('ops.internal');
    const nowUnix = Math.floor(Date.now() / 1000);
    const snapshot = buildMockSnapshot(nowUnix);
    globalThis.fetch = makeMockFetch({ domain: 'ops.internal', snapshot });
    const app = await bootApp({ connectLive: false });
    activeShell = app.shell;
    store.applySnapshot(snapshot);

    const banner = document.getElementById('deadman-banner');
    expect(banner.hidden).toBe(true);

    // Advance evaluation time by 42s (> 30s threshold) without a new heartbeat
    store.evaluateHeartbeat(nowUnix + 42);

    expect(banner.hidden).toBe(false);
    expect(banner.getAttribute('role')).toBe('alert');
    expect(banner.textContent).toContain('Control Plane Unreachable — Read-Only KV Snapshot Active');

    // KV state remains visible & live on Overview while mutating controls are disabled
    const mainEl = document.getElementById('main-content');
    expect(mainEl.textContent).toContain('go-gateway-svc');
    const disabledBtns = mainEl.querySelectorAll('button[aria-disabled="true"]');
    expect(disabledBtns.length).toBeGreaterThan(0);

    // Recovery clears banner automatically
    store.updateDeadman({ status: 'healthy', last_beat_unix: nowUnix + 45, stale_seconds: 1 });
    expect(banner.hidden).toBe(true);
  });

  // =========================================================================
  // ACCEPTANCE TEST 6: WCAG 2.1 AA (axe-core) Across ALL 11 Routes + Keyboard Parity
  // =========================================================================
  it('Test 6: passes axe-core WCAG 2.1 AA with zero critical/serious violations across all 11 routes and supports keyboard parity', async () => {
    setupDocumentShell('ops.internal');
    const calls = [];
    const snapshot = buildMockSnapshot();
    globalThis.fetch = makeMockFetch({ domain: 'ops.internal', snapshot, calls });
    const app = await bootApp({ connectLive: false });
    activeShell = app.shell;
    store.applySnapshot(snapshot);

    const allElevenRoutes = [
      '/',
      '/repos/admin/java-inventory-svc/pipeline',
      '/dev',
      '/stage',
      '/prod',
      '/repos/admin/python-ml-risk-svc/logs',
      '/code',
      '/grafana',
      '/incidents',
      '/reports',
      '/evals',
    ];

    for (const routePath of allElevenRoutes) {
      router.navigate(routePath);
      await new Promise((r) => setTimeout(r, 20));
      const results = await axe.run(document.body, {
        iframes: false,
        rules: {
          // jsdom lacks layout/canvas color computation; contrast tokens are verified in CSS matrix
          'color-contrast': { enabled: false },
        },
      });
      const severe = results.violations.filter((v) => v.impact === 'critical' || v.impact === 'serious');
      expect(severe, `Axe violations on ${routePath}: ${JSON.stringify(severe, null, 2)}`).toEqual([]);
    }

    // Verify Keyboard Parity on 5-Swimlane Pipeline Board (Enter -> ArrowRight -> Enter opens <dialog>)
    router.navigate('/repos/admin/java-inventory-svc/pipeline');
    await new Promise((r) => setTimeout(r, 20));
    const card = document.querySelector('[data-commit-sha="9876abc111"]');
    card.focus();
    card.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    card.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true })); // stage
    card.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true })); // prod
    card.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    await new Promise((r) => setTimeout(r, 20));

    const kbDialog = document.getElementById('promotion-confirm-dialog');
    expect(kbDialog).toBeTruthy();
    expect(kbDialog.hasAttribute('open')).toBe(true);
    kbDialog.close();

    // Verify Cmd+K Command Palette opens native <dialog>
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', metaKey: true, bubbles: true }));
    const palette = document.getElementById('cmd-palette');
    expect(palette).toBeTruthy();
    expect(palette.hasAttribute('open')).toBe(true);
    palette.close();

    // Verify /logs: DLP redaction pills, Jump to Crash (Previous: true), and Polyglot Profiler
    router.navigate('/repos/admin/python-ml-risk-svc/logs');
    await new Promise((r) => setTimeout(r, 20));
    expect(document.querySelectorAll('.dlp-chip').length).toBeGreaterThanOrEqual(2);
    document.querySelector('[data-testid="jump-to-crash-btn"]').click();
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.some((c) => c.url.includes('/logs/tail') && c.url.includes('previous=true'))).toBe(true);
    expect(document.querySelector('[data-testid="crash-tail-divider"]').hidden).toBe(false);

    // Verify /incidents Human RCA Feedback
    router.navigate('/incidents');
    await new Promise((r) => setTimeout(r, 20));
    expect(document.getElementById('main-content').textContent).toContain('Causal Cascade Collapse');
    const accurateBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent.includes('Accurate RCA'));
    accurateBtn.click();
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.some((c) => c.method === 'POST' && c.url.includes('/incidents/INC-402/feedback'))).toBe(true);

    // Verify /reports all 6 tabs
    router.navigate('/reports');
    await new Promise((r) => setTimeout(r, 20));
    const reportTabs = Array.from(document.querySelectorAll('[data-report-tab]')).map((b) => b.getAttribute('data-report-tab'));
    expect(reportTabs).toEqual(['dora', 'slo', 'security', 'finops', 'postmortems', 'ai-eval']);

    // Verify /evals Qwen 4 vs Gemini scoreboard
    router.navigate('/evals');
    await new Promise((r) => setTimeout(r, 20));
    const evalText = document.getElementById('main-content').textContent;
    expect(evalText).toContain('Qwen 4');
    expect(evalText).toContain('Google Gemini');
    expect(evalText).toContain('$4.20 / $10.00');

    // Verify BFF Auth Session dialog posts to /api/v1/auth/session and NEVER stores token in localStorage/sessionStorage
    const authDialog = openAuthSessionDialog();
    authDialog.querySelector('#auth-operator-id').value = 'jay';
    authDialog.querySelector('#auth-bearer-token').value = 'tok_live_never_persist';
    authDialog.querySelector('form').dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.some((c) => c.method === 'POST' && c.url === '/api/v1/auth/session')).toBe(true);
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
    expect(JSON.stringify(store.getState())).not.toContain('tok_live_never_persist');
  });
});
