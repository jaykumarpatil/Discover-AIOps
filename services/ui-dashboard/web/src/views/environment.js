/**
 * Routes `/dev`, `/stage`, `/prod` — Separate Environment Consoles.
 *
 * CRITICAL SECURITY INVARIANT (3-Layer prod Exclusion):
 * On `/prod` (`env === 'prod'`), Chaos fault-injection controls and Telepresence
 * intercept panels/badges/buttons MUST NOT be mounted in the DOM at all!
 */

import { api } from '../lib/api.js';
import { getEnvServiceUrl, getUiConfig } from '../lib/config.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el } from '../lib/sanitize.js';
import { announceAssertive, announcePolite, safeCloseDialog, safeShowModal, togglePopoverElement } from '../lib/a11y.js';
import { createModalDialog, mutationButton, statusBadge } from '../components/ui.js';
import { openSecretsModal } from '../components/secrets-modal.js';
import { openPromotionDrawer } from './pipeline.js';

let envSearch = '';
let envFilter = 'all';

function formatCountdown(expiresAt) {
  if (!expiresAt) return '15:00';
  const diffMs = new Date(expiresAt).getTime() - Date.now();
  if (Number.isNaN(diffMs)) return '15:00';
  if (diffMs <= 0) return '00:00';
  const totalSec = Math.floor(diffMs / 1000);
  const mins = String(Math.floor(totalSec / 60)).padStart(2, '0');
  const secs = String(totalSec % 60).padStart(2, '0');
  return `${mins}:${secs}`;
}

/**
 * NON-PROD ONLY: Chaos Fault Injection Modal (NEVER called or mounted on /prod).
 */
function openNonProdChaosModal({ env, owner, repo, readOnly }) {
  if (env === 'prod') return null; // Hard runtime guard

  const existing = document.getElementById('chaos-injection-dialog');
  if (existing) existing.remove();

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'chaos-injection-dialog',
    title: `Inject Controlled Chaos Fault — ${owner}/${repo} (${env})`,
    lightDismiss: false,
    onClose: () => dialog.remove(),
  });

  const durationInput = el('input', { id: 'chaos-duration', type: 'number', min: '30', max: '300', value: '60', required: true });
  const evalCheck = el('input', { id: 'chaos-eval', type: 'checkbox', checked: true });
  const errBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

  const scenarios = [
    { value: 'oom_memory_leak', label: 'OOM Memory Leak' },
    { value: 'http_500_burst', label: 'HTTP 500 Burst' },
    { value: 'p99_latency_spike', label: 'p99 Latency Spike' },
    { value: 'crashloop_backoff', label: 'CrashLoopBackOff' },
    { value: 'out_of_band_drift', label: 'Out-of-Band K8s Drift' },
  ];

  const form = el(
    'form',
    {
      id: 'chaos-fault-form',
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        if (readOnly) return;
        errBox.hidden = true;
        const scenario = form.querySelector('input[name="chaos_scenario"]:checked')?.value || 'http_500_burst';
        try {
          await api.injectChaos(env, owner, repo, {
            scenario,
            duration_sec: Number(durationInput.value) || 60,
            register_eval: evalCheck.checked,
          });
          announcePolite(`Injected ${scenario} chaos fault on ${owner}/${repo} in ${env}.`);
          safeCloseDialog(dialog, 'injected');
        } catch (err) {
          errBox.textContent = `${err.code}: ${err.message}`;
          errBox.hidden = false;
        }
      },
    },
    errBox,
    el(
      'fieldset',
      { className: 'card-subtle stack' },
      el('legend', { className: 'field-label' }, 'Fault Scenario'),
      ...scenarios.map((sc, idx) =>
        el(
          'label',
          { className: 'flex-row' },
          el('input', { type: 'radio', name: 'chaos_scenario', value: sc.value, checked: idx === 1 }),
          el('span', {}, sc.label)
        )
      )
    ),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'chaos-duration' }, 'Duration (30s–300s)'), durationInput),
    el('label', { className: 'flex-row' }, evalCheck, el('span', {}, 'Register Ground Truth for /evals (Qwen 4 vs Gemini)'))
  );

  bodyEl.appendChild(form);
  footerEl.append(
    el('button', { type: 'button', className: 'btn', autofocus: true, onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel'),
    el('button', { type: 'submit', form: 'chaos-fault-form', className: 'btn btn-danger', 'aria-disabled': readOnly ? 'true' : null }, 'Inject Fault')
  );

  document.body.appendChild(dialog);
  safeShowModal(dialog);
  return dialog;
}

/**
 * NON-PROD ONLY: Telepresence Intercept controls (NEVER called or mounted on /prod).
 */
function buildNonProdTelepresenceControls({ env, repo, operatorId }) {
  if (env === 'prod') return [];

  const popId = `tp-popover-${env}-${repo}`;
  const port = repo.includes('node') ? '3001' : repo.includes('java') ? '8080' : repo.includes('python') ? '8000' : '8080';
  const cmdText = `telepresence connect\ntelepresence intercept ${repo} -n ${env} --port ${port}:${port} --http-header x-dev-user=${operatorId || 'dev'}`;

  const popover = el(
    'div',
    { id: popId, popover: 'auto', className: 'anchored-overlay stack' },
    el('strong', {}, `Telepresence Local Intercept (${env} only)`),
    el('pre', { className: 'card-subtle mono', style: 'margin:0;white-space:pre-wrap;font-size:12px;' }, cmdText),
    el('span', { className: 'muted', style: 'font-size:12px;' }, 'GitOps Drift Detector automatically ignores the injected traffic-agent sidecar.'),
    el(
      'button',
      {
        type: 'button',
        className: 'btn btn-primary btn-sm',
        onClick: () => {
          navigator.clipboard?.writeText?.(cmdText).catch(() => {});
          announcePolite('Copied Telepresence intercept command to clipboard.');
        },
      },
      'Copy Commands'
    )
  );

  const triggerBtn = el(
    'button',
    {
      type: 'button',
      className: 'btn btn-sm',
      popovertarget: popId,
      'data-nonprod-control': 'telepresence',
      onClick: () => togglePopoverElement(popover),
    },
    '⇄ Intercept Locally'
  );

  return [triggerBtn, popover];
}

function renderProdHitlQueue(state, readOnly, onRefresh) {
  const pending = state.approvals || [];
  if (pending.length === 0) {
    return el(
      'section',
      { className: 'card flex-between', 'aria-label': 'Production HITL Approvals' },
      el('div', { className: 'flex-row' }, statusBadge('healthy', '0 Pending HITL Approvals'), el('span', { className: 'secondary' }, 'All production rollouts and secrets are reconciled.')),
      null
    );
  }

  return el(
    'section',
    { className: 'callout callout-prod stack', 'aria-label': 'Pending HITL Approvals' },
    el('h2', { className: 'sub-heading', style: 'margin:0;' }, `Pending HITL Approvals (${pending.length}) — Requires Authenticated Session + X-Operator-ID`),
    ...pending.map((apr) => {
      const countdown = formatCountdown(apr.expires_at);
      const isExpired = countdown === '00:00';
      const opInput = el('input', {
        id: `hitl-op-${apr.approval_id}`,
        type: 'text',
        value: state.auth.operatorId || '',
        'aria-label': `Operator ID for ${apr.approval_id}`,
        required: true,
      });
      const reasonInput = el('input', {
        id: `hitl-reason-${apr.approval_id}`,
        type: 'text',
        placeholder: 'Verified in stage; approving rollout',
        'aria-label': `Approval reason for ${apr.approval_id}`,
        required: true,
      });
      const migCheck = el('input', { id: `hitl-mig-${apr.approval_id}`, type: 'checkbox' });
      const feedbackBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

      async function resolve(action) {
        feedbackBox.hidden = true;
        if (action === 'approve' && apr.db_migration_lock && !migCheck.checked) {
          feedbackBox.textContent = 'MIGRATION_CONFIRM_REQUIRED: Acknowledge forward-only DB migration risk before approving.';
          feedbackBox.hidden = false;
          return;
        }
        try {
          if (opInput.value.trim()) {
            store.setAuth({ authenticated: state.auth.authenticated, operatorId: opInput.value.trim() });
          }
          await api.resolveApproval(apr.approval_id, action, {
            resource_version: apr.resource_version,
            reason: reasonInput.value.trim() || `Operator ${action}`,
            confirm_migration_risk: migCheck.checked,
          });
          announcePolite(`Approval ${apr.approval_id} ${action}d.`);
          onRefresh();
        } catch (err) {
          feedbackBox.textContent =
            err.status === 409
              ? `ResourceVersion Conflict (${err.code}): ${err.message} — Refresh & Re-evaluate.`
              : err.status === 410
              ? `Approval Expired (${err.code}): Re-trigger action from Pipeline or Stage.`
              : `${err.code}: ${err.message}`;
          feedbackBox.hidden = false;
        }
      }

      return el(
        'article',
        { className: 'card stack', 'data-approval-id': apr.approval_id },
        el(
          'div',
          { className: 'flex-between' },
          el('strong', {}, `#${apr.approval_id} · ${apr.action || 'PROD PROMOTE'} · ${apr.owner || 'admin'}/${apr.repo}`),
          statusBadge(isExpired ? 'critical' : 'prod', isExpired ? 'Approval Expired (00:00)' : `TTL: ${countdown}`)
        ),
        el(
          'div',
          { className: 'flex-row' },
          statusBadge(apr.cosign_verified === false ? 'critical' : 'healthy', apr.cosign_verified === false ? 'Cosign Failed' : 'Cosign Verified'),
          statusBadge((apr.trivy_critical ?? 0) > 0 ? 'critical' : 'healthy', `Trivy Critical: ${apr.trivy_critical ?? 0}`),
          el('span', { className: 'domain-chip tabular-nums' }, `Risk: ${apr.risk_score ?? 24}`),
          el('span', { className: 'domain-chip tabular-nums' }, `RV: ${apr.resource_version || 'rv-1'}`)
        ),
        apr.db_migration_lock
          ? el(
              'label',
              { className: 'callout callout-danger flex-row' },
              migCheck,
              el('span', {}, 'DB Migration Lock Active — I acknowledge forward-only DB schema migration risk')
            )
          : null,
        feedbackBox,
        el(
          'div',
          { className: 'flex-row' },
          opInput,
          reasonInput,
          mutationButton('Reject', {
            className: 'btn btn-danger btn-sm',
            readOnly: readOnly || isExpired,
            onClick: () => resolve('reject'),
          }),
          mutationButton('✓ Approve Rollout', {
            className: 'btn btn-success btn-sm',
            readOnly: readOnly || isExpired,
            onClick: () => resolve('approve'),
          })
        )
      );
    })
  );
}

export function renderEnvironment(container, env) {
  const isProd = env === 'prod';
  const state = store.getState();
  const cfg = getUiConfig();
  const readOnly = store.isReadOnlyDegraded();
  const llmLabel = cfg.llm_by_env?.[env] || (env === 'dev' ? 'LM Studio (Qwen 4)' : 'Google Gemini');

  const envTitleMap = {
    dev: 'Dev Environment Console',
    stage: 'Stage Environment Console',
    prod: 'Production Environment Console',
  };

  const repos = state.repos.filter((r) => {
    if (envFilter === 'active' && r.state !== 'active') return false;
    if (envFilter === 'blank' && r.state !== 'blank') return false;
    if (envFilter === 'drifted' && !state.drift?.[`${env}.${r.owner}.${r.repo}`]?.drifted) return false;
    if (!isProd && envFilter === 'intercepted' && !state.intercepts?.[`${env}.${r.owner}.${r.repo}`]) return false;
    if (envSearch) {
      const q = envSearch.toLowerCase();
      if (!r.repo.toLowerCase().includes(q)) return false;
    }
    return true;
  });

  const filterButtons = ['all', 'active', 'blank', 'drifted', ...(isProd ? [] : ['intercepted'])];

  const serviceCards = repos.map((r) => {
    const key = `${env}.${r.owner}.${r.repo}`;
    const dep = state.deployments?.[key] || {};
    const canary = state.canaries?.[key] || null;
    const drift = state.drift?.[key] || null;
    const intercept = isProd ? null : (state.intercepts?.[key] || null);
    const serviceUrl = getEnvServiceUrl(env, r.repo);

    if (r.state === 'blank' || r.state === 'detached') {
      return el(
        'article',
        { className: 'card stack', 'data-env-service': r.repo },
        el(
          'div',
          { className: 'flex-between' },
          el('h2', { className: 'sub-heading', style: 'margin:0;' }, `${r.repo} (${r.owner})`),
          statusBadge(r.state, r.state === 'blank' ? 'Blank (Paused)' : 'Detached')
        ),
        el('p', { className: 'secondary', style: 'margin:0;' }, 'No K8s deployment yet. SLO, Synthetic Prober & Drift Detection: Paused / N/A (0 alarms).'),
        el(
          'div',
          { className: 'flex-row' },
          el('button', { type: 'button', className: 'btn btn-primary btn-sm', onClick: () => router.navigate(`/code?repo=${encodeURIComponent(`${r.owner}/${r.repo}`)}`) }, 'Open in VS Code'),
          el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/pipeline`) }, 'Pipeline Board')
        )
      );
    }

    const canaryWeight = canary?.canary_weight ?? canary?.weight ?? 0;
    const actionsRow = el(
      'div',
      { className: 'flex-row' },
      env === 'stage' && dep.sha
        ? mutationButton(`Promote ${String(dep.sha).slice(0, 7)} to Prod →`, {
            className: 'btn btn-prod btn-sm',
            readOnly,
            onClick: () =>
              openPromotionDrawer({
                owner: r.owner,
                repo: r.repo,
                commit: { sha: dep.sha, short_sha: String(dep.sha).slice(0, 7), cosign_verified: true, trivy_critical: 0 },
                targetEnv: 'prod',
              }),
          })
        : null,
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/pipeline`) }, 'Pipeline Board'),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/logs?env=${env}`) }, 'Logs'),
      mutationButton(isProd ? 'Secrets & Config (HITL)' : 'Secrets & Config', {
        className: isProd ? 'btn btn-prod btn-sm' : 'btn btn-sm',
        readOnly,
        onClick: () => openSecretsModal({ owner: r.owner, repo: r.repo, env, readOnly }),
      }),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/code?repo=${encodeURIComponent(`${r.owner}/${r.repo}`)}`) }, 'Open in VS Code'),
      // STRICT /prod EXCLUSION: Telepresence & Chaos controls are ONLY mounted when !isProd
      ...(!isProd ? buildNonProdTelepresenceControls({ env, owner: r.owner, repo: r.repo, operatorId: state.auth.operatorId }) : []),
      ...(!isProd
        ? [
            mutationButton('⚡ Inject Chaos', {
              className: 'btn btn-danger btn-sm',
              readOnly,
              'data-nonprod-control': 'chaos',
              onClick: () => openNonProdChaosModal({ env, owner: r.owner, repo: r.repo, readOnly }),
            }),
          ]
        : [])
    );

    return el(
      'article',
      { className: 'card stack', 'data-env-service': r.repo },
      el(
        'div',
        { className: 'flex-between' },
        el(
          'div',
          { className: 'flex-row' },
          el('h2', { className: 'sub-heading', style: 'margin:0;' }, `${r.repo} (${r.owner})`),
          r.language ? el('span', { className: 'domain-chip' }, r.language) : null,
          statusBadge('active', 'Active'),
          drift?.drifted ? statusBadge('drift', `Drift: ${drift.summary || 'Out-of-band'}`) : statusBadge('healthy', 'Drift: Clean'),
          // STRICT /prod EXCLUSION: Intercept badge ONLY rendered on dev/stage
          !isProd && intercept ? statusBadge('intercepted', `Intercepted → Local (@${intercept.operator || 'dev'})`) : null
        ),
        el('a', { href: serviceUrl, target: '_blank', rel: 'noopener noreferrer', className: 'mono', style: 'color:var(--status-dev-fg);font-size:12px;' }, `${serviceUrl} ↗`)
      ),
      el(
        'div',
        { className: 'grid-2' },
        el(
          'div',
          { className: 'card-subtle stack' },
          el('strong', {}, 'Deploy & Gateway API Canary'),
          el('div', { className: 'tabular-nums' }, `Active SHA: ${dep.sha ? String(dep.sha).slice(0, 7) : '—'} · Pods: ${dep.pods_ready ?? '2/2'}`),
          canary
            ? el(
                'div',
                { className: 'stack', style: 'gap:6px;' },
                el('div', { className: 'flex-between tabular-nums' }, el('span', {}, `Canary ${canary.canary_sha ? String(canary.canary_sha).slice(0, 7) : ''}`), el('span', {}, `${canaryWeight}%`)),
                el('div', { className: 'progress-track', role: 'progressbar', 'aria-label': `${r.repo} canary weight`, 'aria-valuenow': String(canaryWeight), 'aria-valuemin': '0', 'aria-valuemax': '100' }, el('div', { className: 'progress-fill', style: `width:${canaryWeight}%;` })),
                mutationButton(isProd ? 'Abort Canary (HITL)' : 'Abort Canary', {
                  className: 'btn btn-danger btn-sm',
                  readOnly,
                  onClick: async () => {
                    try {
                      await api.abortCanary(r.owner, r.repo, env, canary.canary_id || 'active', {
                        reason: 'Operator abort from console',
                        resource_version: dep.resource_version || 'rv-1',
                      });
                      announcePolite(`Canary abort requested for ${r.repo} in ${env}.`);
                    } catch (err) {
                      announceAssertive(err.message);
                    }
                  },
                })
              )
            : el('span', { className: 'muted' }, 'No active canary rollout.'),
          drift?.drifted
            ? mutationButton(isProd ? 'Reconcile Drift (HITL)' : 'Reconcile Drift', {
                className: 'btn btn-sm',
                readOnly,
                onClick: async () => {
                  try {
                    await api.reconcileDrift(r.owner, r.repo, env, {
                      reason: 'Restore GitOps desired state',
                      resource_version: dep.resource_version || 'rv-1',
                    });
                    announcePolite(`Drift reconcile requested for ${r.repo} in ${env}.`);
                  } catch (err) {
                    announceAssertive(err.message);
                  }
                },
              })
            : null
        ),
        el(
          'div',
          { className: 'card-subtle stack' },
          el('strong', {}, 'SLO & Golden Signals (30d Window)'),
          el('div', { className: 'tabular-nums' }, `Error Budget Remaining: ${dep.error_budget_pct ?? '99.2'}% · Burn Rate 1h: ${dep.burn_rate_1h ?? '0.2x'}`),
          el('div', { className: 'tabular-nums secondary' }, `RPS: ${dep.rps ?? '42.0'} · 5xx: ${dep.err_5xx_pct ?? '0.00'}% · p99: ${dep.p99_ms ?? '24'}ms`),
          !isProd ? el('div', { className: 'tabular-nums' }, `Runtime Contract Violations: ${dep.contract_violations ?? 0}`) : null,
          el(
            'div',
            { className: 'flex-between' },
            el('span', { className: 'muted', style: 'font-size:12px;' }, 'FinOps: Right-sizing recommendation ready'),
            mutationButton('Open Right-Sizing PR', {
              className: 'btn btn-sm',
              readOnly,
              onClick: async () => {
                try {
                  await api.openRightsizePr(r.owner, r.repo, env);
                  announcePolite(`Opened FinOps right-sizing PR for ${r.repo}.`);
                } catch (err) {
                  announceAssertive(err.message);
                }
              },
            })
          )
        )
      ),
      actionsRow
    );
  });

  const envHeaderBadges = [
    statusBadge(env, env.toUpperCase()),
    el('span', { className: 'domain-chip' }, `LLM: ${llmLabel}`),
  ];

  if (isProd) {
    envHeaderBadges.push(statusBadge('prod', 'Prod Hardened · Cosign, Trivy & Authenticated HITL Enforced'));
  }

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, envTitleMap[env]),
      el('div', { className: 'flex-row' }, ...envHeaderBadges)
    ),
    isProd ? renderProdHitlQueue(state, readOnly, () => store.refreshSnapshot()) : null,
    env === 'stage' && state.repos.some((r) => r.has_db_migration)
      ? el('div', { className: 'callout callout-warn' }, 'Stage Migration Lock Notice: Forward-only DB migrations require explicit confirmation before promotion.')
      : null,
    el(
      'div',
      { className: 'flex-row' },
      el('input', {
        type: 'search',
        'aria-label': `Search ${env} services`,
        placeholder: 'Search services...',
        value: envSearch,
        onInput: (e) => {
          envSearch = e.target.value;
          renderEnvironment(container, env);
        },
      }),
      ...filterButtons.map((f) =>
        el(
          'button',
          {
            type: 'button',
            className: `btn btn-sm ${envFilter === f ? 'btn-primary' : ''}`,
            'aria-pressed': envFilter === f ? 'true' : 'false',
            onClick: () => {
              envFilter = f;
              renderEnvironment(container, env);
            },
          },
          f.charAt(0).toUpperCase() + f.slice(1)
        )
      )
    ),
    serviceCards.length > 0
      ? el('div', { className: 'stack' }, ...serviceCards)
      : el('div', { className: 'callout' }, `No services match the current filter in ${env}.`)
  );
}
