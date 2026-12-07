/**
 * Route `/repos/:owner/:repo/pipeline` — 5-Swimlane Visual Drag-and-Drop PR & Commit Release Board
 * + Keyboard Move Parity + A2A Sync Train Banner + Confirmation Drawers (NEVER silent prod mutation!).
 */

import { api } from '../lib/api.js';
import { getEnvServiceUrl, getGiteaRepoUrl } from '../lib/config.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el } from '../lib/sanitize.js';
import { announceAssertive, announcePolite, hidePopoverElement, safeCloseDialog, safeShowModal, togglePopoverElement } from '../lib/a11y.js';
import { codeDiffViewer, createModalDialog, mutationButton, statusBadge } from '../components/ui.js';

const SWIMLANES = [
  { id: 'open_prs', title: '1. Open PRs', badge: 'neutral' },
  { id: 'main', title: '2. Ready / main Commits', badge: 'healthy' },
  { id: 'dev', title: '3. dev (LM Studio Qwen 4)', badge: 'dev' },
  { id: 'stage', title: '4. stage (Google Gemini)', badge: 'stage' },
  { id: 'prod', title: '5. prod (Google Gemini)', badge: 'prod' },
];

const pipelineCache = new Map();

/**
 * Evaluates client-side drag/drop & keyboard move gate rules before opening a Confirmation Drawer.
 * Server re-verifies authoritatively on preflight & mutation endpoints.
 */
export function evaluateDropGate(item, targetLane, { syncTrain = null, leases = {}, owner = '', repo = '' } = {}) {
  if (!item) return { allowed: false, reason: 'No item selected.' };

  if (item.type === 'pr') {
    if (targetLane === 'close_pr') {
      return { allowed: true, action: 'close_pr', hint: 'Drop to open Close/Archive PR confirmation dialog' };
    }
    if (targetLane === 'stage' || targetLane === 'prod') {
      return { allowed: false, reason: 'Merge PR to main/dev first before promoting to stage/prod.' };
    }
    if (targetLane === 'main' || targetLane === 'dev') {
      const ci = item.ci || {};
      if (ci.tests === 'fail') return { allowed: false, reason: `PR #${item.index} failed required CI tests.` };
      if (item.mergeable === false) return { allowed: false, reason: `PR #${item.index} has merge conflicts.` };
      if ((ci.trivy_critical ?? 0) > 0) {
        return { allowed: false, reason: `PR #${item.index} failed Trivy scan (${ci.trivy_critical} CRITICAL CVE).` };
      }
      if (ci.cdct === 'fail') return { allowed: false, reason: `PR #${item.index} failed CDCT contract check.` };
      if (ci.timeout_budget === 'fail') {
        return { allowed: false, reason: `PR #${item.index} violated upstream/downstream timeout budget.` };
      }
      if (item.sync_train_id && syncTrain && syncTrain.status !== 'merged') {
        return {
          allowed: false,
          reason: `PR #${item.index} belongs to active A2A Sync Train ${item.sync_train_id}; independent merge is blocked.`,
        };
      }
      return {
        allowed: true,
        action: 'merge_pr',
        autoDeployDev: targetLane === 'dev',
        hint: targetLane === 'dev' ? 'Drop to open Merge & Auto-Deploy Dev Drawer' : 'Drop to open Merge Preview Drawer',
      };
    }
    return { allowed: false, reason: 'PR is already in Open PRs.' };
  }

  if (item.type === 'commit') {
    if (targetLane === 'close_pr') {
      return { allowed: false, reason: 'Only Open PR cards can be closed/archived.' };
    }
    if (targetLane === 'open_prs' || targetLane === 'main') {
      return { allowed: false, reason: 'Commits can only be deployed or rolled back onto dev, stage, or prod.' };
    }
    if (['dev', 'stage', 'prod'].includes(targetLane)) {
      const leaseKey = `lease.${targetLane}.${owner}.${repo}`;
      if (leases?.[leaseKey]?.active) {
        return { allowed: false, reason: `Deploy lease locked on (${targetLane}, ${owner}/${repo}).` };
      }
      if (targetLane === 'prod') {
        if (item.cosign_verified === false) {
          return { allowed: false, reason: `Commit ${item.short_sha || item.sha} failed Cosign signature verification.` };
        }
        if ((item.trivy_critical ?? 0) > 0) {
          return { allowed: false, reason: `Commit ${item.short_sha || item.sha} blocked: Trivy CRITICAL > 0.` };
        }
        return {
          allowed: true,
          action: 'deploy_commit',
          targetEnv: 'prod',
          hint: 'Drop to open Prod HITL Promotion Confirmation Drawer',
        };
      }
      return {
        allowed: true,
        action: 'deploy_commit',
        targetEnv: targetLane,
        hint: `Drop to open ${targetLane} Promotion / Rollback Confirmation Drawer`,
      };
    }
  }

  return { allowed: false, reason: 'Unsupported drop target.' };
}

export function openMergePreviewDrawer({ owner, repo, pr, autoDeployDev = false, onSuccess }) {
  const existing = document.getElementById('merge-preview-dialog');
  if (existing) existing.remove();

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'merge-preview-dialog',
    title: `Merge PR #${pr.index} into main${autoDeployDev ? ' (+ Auto-Deploy dev)' : ''}`,
    lightDismiss: false,
    onClose: () => dialog.remove(),
  });

  const diffHolder = el('div', {}, el('p', { className: 'muted' }, 'Loading PR diff...'));
  const msgInput = el('input', {
    id: 'merge-commit-msg',
    type: 'text',
    value: `${pr.title} (#${pr.index})`,
    required: true,
  });
  const errBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });
  const ci = pr.ci || {};

  const form = el(
    'form',
    {
      id: 'merge-pr-form',
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        errBox.hidden = true;
        const strategy = form.querySelector('input[name="merge_strategy"]:checked')?.value || 'squash';
        try {
          await api.mergePull(owner, repo, pr.index, {
            strategy,
            commit_message: msgInput.value.trim(),
            auto_deploy_dev: autoDeployDev,
          });
          announcePolite(`Merged PR #${pr.index} using ${strategy} strategy.`);
          safeCloseDialog(dialog, 'merged');
          onSuccess?.();
        } catch (err) {
          errBox.textContent = `${err.code}: ${err.message}`;
          errBox.hidden = false;
        }
      },
    },
    errBox,
    el(
      'div',
      { className: 'flex-row' },
      statusBadge(ci.tests === 'fail' ? 'critical' : 'healthy', `Tests: ${ci.tests || 'pass'}`),
      statusBadge(ci.cdct === 'fail' ? 'critical' : 'healthy', `CDCT: ${ci.cdct || 'pass'}`),
      statusBadge(ci.timeout_budget === 'fail' ? 'critical' : 'healthy', `Timeout Budget: ${ci.timeout_budget || 'pass'}`),
      statusBadge((ci.trivy_critical ?? 0) > 0 ? 'critical' : 'healthy', `Trivy Critical: ${ci.trivy_critical ?? 0}`),
      statusBadge(ci.sbom === false ? 'drift' : 'healthy', `Syft SBOM: ${ci.sbom === false ? 'Missing' : 'OK'}`)
    ),
    diffHolder,
    el(
      'fieldset',
      { className: 'card-subtle flex-row' },
      el('legend', { className: 'field-label' }, 'Merge Strategy'),
      el('label', { className: 'flex-row' }, el('input', { type: 'radio', name: 'merge_strategy', value: 'squash', checked: true }), 'Squash and Merge'),
      el('label', { className: 'flex-row' }, el('input', { type: 'radio', name: 'merge_strategy', value: 'merge' }), 'Create Merge Commit'),
      el('label', { className: 'flex-row' }, el('input', { type: 'radio', name: 'merge_strategy', value: 'rebase' }), 'Rebase and Merge')
    ),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'merge-commit-msg' }, 'Commit Message'), msgInput)
  );

  bodyEl.appendChild(form);
  footerEl.append(
    el('button', { type: 'button', className: 'btn', onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel'),
    el('button', { type: 'submit', form: 'merge-pr-form', className: 'btn btn-success' }, 'Confirm Merge')
  );

  document.body.appendChild(dialog);
  safeShowModal(dialog);

  api
    .getPullDiff(owner, repo, pr.index)
    .then(({ data }) => {
      diffHolder.replaceChildren(
        codeDiffViewer({
          label: `Diff for PR #${pr.index}`,
          files: data?.files || [],
        })
      );
    })
    .catch(() => {
      diffHolder.replaceChildren(
        codeDiffViewer({
          label: `Diff for PR #${pr.index}`,
          files: [{ path: 'README.md', original: '// Previous revision', modified: `// PR #${pr.index}: ${pr.title}` }],
        })
      );
    });

  return dialog;
}

/**
 * Promotion / Point-in-Time Rollback Confirmation Drawer (<dialog>).
 * NEVER executes a POST /promote or POST /rollback until operator explicitly submits this form!
 */
export function openPromotionDrawer({ owner, repo, commit, targetEnv, isRollback = false, currentSha = '', onSuccess }) {
  const existing = document.getElementById('promotion-confirm-dialog');
  if (existing) existing.remove();

  const shortSha = commit.short_sha || String(commit.sha || '').slice(0, 7);
  const title = isRollback
    ? `Point-in-Time Rollback ${targetEnv}: ${String(currentSha).slice(0, 7) || 'current'} → ${shortSha}`
    : `Promote ${shortSha} → ${targetEnv}`;

  let preflight = {
    sha: commit.sha,
    target_env: targetEnv,
    image_digest: commit.image_digest || `sha256:${shortSha}000000`,
    cosign_verified: commit.cosign_verified !== false,
    trivy_critical: commit.trivy_critical ?? 0,
    risk_score: commit.risk_score ?? 24,
    canary_steps: (commit.risk_score ?? 24) >= 70 ? [5, 25, 50, 100] : [10, 50, 100],
    has_db_migration: Boolean(commit.has_db_migration || commit.touches_migrations),
    lease_locked: false,
    resource_version: commit.resource_version || 'rv-latest',
    requires_hitl: targetEnv === 'prod' || Boolean(commit.has_db_migration || commit.touches_migrations),
    blocking_reasons: [],
  };

  let reasonVal = '';
  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'promotion-confirm-dialog',
    title,
    lightDismiss: false,
    isDirty: () => reasonVal.trim().length > 0,
    onClose: () => dialog.remove(),
  });

  const evidenceWrap = el('div', { className: 'stack' });
  const errBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });
  const successBox = el('div', { className: 'callout callout-prod', role: 'status', hidden: true });

  const state = store.getState();
  const opInput = el('input', {
    id: 'promo-operator-id',
    type: 'text',
    value: state.auth.operatorId || '',
    required: true,
  });
  const reasonInput = el('input', {
    id: 'promo-reason',
    type: 'text',
    placeholder: targetEnv === 'prod' ? 'Verified in stage; approving rollout' : 'Promote verified commit',
    required: true,
  });
  reasonInput.addEventListener('input', () => {
    reasonVal = reasonInput.value;
  });

  const migrationCheckbox = el('input', {
    id: 'promo-confirm-migration',
    type: 'checkbox',
    checked: false,
  });

  const migrationBanner = el(
    'div',
    { className: 'callout callout-danger stack', 'data-testid': 'migration-lock-banner', hidden: true },
    el('strong', {}, 'non_auto_rollbackable: Forward-Only DB Schema Migration Detected (migrations/*.sql)'),
    el(
      'label',
      { className: 'flex-row' },
      migrationCheckbox,
      el('span', {}, 'I acknowledge forward-only DB schema migration risk (confirm_migration_risk)')
    )
  );

  const submitBtn = el(
    'button',
    {
      type: 'submit',
      form: 'promotion-confirm-form',
      className: targetEnv === 'prod' ? 'btn btn-prod' : isRollback ? 'btn btn-danger' : 'btn btn-success',
    },
    targetEnv === 'prod' ? 'Queue Prod HITL Approval' : isRollback ? `Confirm Rollback (${targetEnv})` : `Approve & Execute Canary (${targetEnv})`
  );

  function renderEvidence() {
    const hasMigration = Boolean(preflight.has_db_migration || preflight.touches_migrations);
    migrationBanner.hidden = !hasMigration;
    migrationCheckbox.required = hasMigration;

    const stepsText = (preflight.canary_steps || [10, 50, 100]).map((s) => `${s}%`).join(' → ');
    const blocking = preflight.blocking_reasons || [];

    evidenceWrap.replaceChildren(
      el(
        'div',
        { className: 'card-subtle stack' },
        el('div', { className: 'flex-between' }, el('strong', {}, 'Supply-Chain & Preflight Evidence'), el('code', { className: 'tabular-nums' }, `RV: ${preflight.resource_version || '—'}`)),
        el(
          'div',
          { className: 'flex-row' },
          statusBadge(preflight.cosign_verified ? 'healthy' : 'critical', preflight.cosign_verified ? 'Cosign Verified' : 'Cosign Unverified'),
          statusBadge((preflight.trivy_critical ?? 0) === 0 ? 'healthy' : 'critical', `Trivy Critical: ${preflight.trivy_critical ?? 0}`),
          statusBadge((preflight.risk_score ?? 0) >= 70 ? 'drift' : 'canary', `Risk Score: ${preflight.risk_score ?? 0}/100`),
          statusBadge('canary', `Canary: ${stepsText}`)
        ),
        el('div', { className: 'muted mono', style: 'font-size:12px;' }, `Digest: ${preflight.image_digest || 'sha256:verified'}`),
        preflight.requires_hitl
          ? el('div', { className: 'callout callout-prod' }, 'Authenticated HITL Confirmation Required · 15m Approval TTL · Optimistic resourceVersion lock enforced.')
          : null,
        blocking.length > 0
          ? el('div', { className: 'callout callout-danger', role: 'alert' }, `Preflight Blocked: ${blocking.join('; ')}`)
          : null
      )
    );

    const blocked = blocking.length > 0 || !preflight.cosign_verified || (preflight.trivy_critical ?? 0) > 0 || preflight.lease_locked;
    submitBtn.disabled = blocked;
    submitBtn.setAttribute('aria-disabled', blocked ? 'true' : 'false');
  }

  const form = el(
    'form',
    {
      id: 'promotion-confirm-form',
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        errBox.hidden = true;
        successBox.hidden = true;

        const hasMigration = Boolean(preflight.has_db_migration || preflight.touches_migrations);
        if (hasMigration && !migrationCheckbox.checked) {
          errBox.textContent = 'MIGRATION_CONFIRM_REQUIRED: You must check the forward-only DB migration risk acknowledgement.';
          errBox.hidden = false;
          return;
        }

        const operatorId = opInput.value.trim();
        if (operatorId) {
          store.setAuth({ authenticated: store.getState().auth.authenticated, operatorId });
        }

        const payload = {
          target_env: targetEnv,
          reason: reasonInput.value.trim(),
          resource_version: preflight.resource_version,
          confirm_migration_risk: migrationCheckbox.checked,
        };

        try {
          const fn = isRollback ? api.rollbackCommit : api.promoteCommit;
          const res = await fn(owner, repo, commit.sha, payload);
          if (res.status === 202 || res.data?.status === 'hitl_pending') {
            successBox.textContent = `HITL Approval ${res.data?.approval_id || ''} queued for ${targetEnv} (15m TTL).`;
            successBox.hidden = false;
            announceAssertive(`Production approval queued for ${owner}/${repo} commit ${shortSha}.`);
            setTimeout(() => {
              safeCloseDialog(dialog, 'hitl_queued');
              onSuccess?.(res.data);
            }, 50);
          } else {
            announcePolite(`${isRollback ? 'Rollback' : 'Promotion'} initiated for ${shortSha} on ${targetEnv}.`);
            safeCloseDialog(dialog, 'confirmed');
            onSuccess?.(res.data);
          }
        } catch (err) {
          errBox.textContent = `${err.code}: ${err.message}`;
          errBox.hidden = false;
        }
      },
    },
    errBox,
    successBox,
    evidenceWrap,
    migrationBanner,
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'promo-operator-id' }, 'X-Operator-ID'), opInput),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'promo-reason' }, 'Reason / Change Ticket'), reasonInput)
  );

  bodyEl.appendChild(form);
  // Autofocus on Cancel for destructive rollbacks & prod mutations for operator safety
  footerEl.append(
    el('button', { type: 'button', className: 'btn', autofocus: isRollback || targetEnv === 'prod', onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel'),
    submitBtn
  );

  renderEvidence();
  document.body.appendChild(dialog);
  safeShowModal(dialog);

  // Immediately hydrate authoritative server preflight on drawer open (GET only — zero mutation!)
  api
    .getCommitPreflight(owner, repo, commit.sha, targetEnv)
    .then(({ data }) => {
      if (data) {
        preflight = { ...preflight, ...data };
        renderEvidence();
      }
    })
    .catch(() => {});

  return dialog;
}

function openClosePrDialog({ owner, repo, pr, onSuccess }) {
  const existing = document.getElementById('close-pr-dialog');
  if (existing) existing.remove();

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'close-pr-dialog',
    title: `Close / Archive PR #${pr.index}`,
    lightDismiss: false,
    onClose: () => dialog.remove(),
  });

  const reasonInput = el('input', { id: 'close-pr-reason', type: 'text', placeholder: 'Superseded or rejected', required: true });
  const form = el(
    'form',
    {
      id: 'close-pr-form',
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        try {
          await api.closePull(owner, repo, pr.index, reasonInput.value.trim());
          announcePolite(`Closed PR #${pr.index}.`);
          safeCloseDialog(dialog, 'closed');
          onSuccess?.();
        } catch (err) {
          announceAssertive(err.message);
        }
      },
    },
    el('p', { className: 'secondary' }, `Confirm closing PR #${pr.index} ("${pr.title}").`),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'close-pr-reason' }, 'Reason'), reasonInput)
  );

  bodyEl.appendChild(form);
  footerEl.append(
    el('button', { type: 'button', className: 'btn', autofocus: true, onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel'),
    el('button', { type: 'submit', form: 'close-pr-form', className: 'btn btn-danger' }, 'Close PR')
  );

  document.body.appendChild(dialog);
  safeShowModal(dialog);
}

export function renderPipeline(container, params, { skipFetch = false } = {}) {
  const { owner, repo } = params;
  const cacheKey = `${owner}/${repo}`;
  const state = store.getState();
  const readOnly = store.isReadOnlyDegraded();

  if (!skipFetch) {
    api
      .getPipeline(owner, repo)
      .then(({ data }) => {
        if (data) {
          pipelineCache.set(cacheKey, data);
          if (router.current.name === 'pipeline' && router.current.params.repo === repo) {
            renderPipeline(container, params, { skipFetch: true });
          }
        }
      })
      .catch(() => {});
  }

  const data = pipelineCache.get(cacheKey) || {
    repo: state.repos.find((r) => r.owner === owner && r.repo === repo) || { owner, repo, state: 'active' },
    sync_train: state.sync_trains.find((t) => (t.repos || []).includes(repo) || t.source_repo === repo) || null,
    open_prs: [],
    main_commits: [],
    envs: {
      dev: state.deployments?.[`dev.${owner}.${repo}`] || {},
      stage: state.deployments?.[`stage.${owner}.${repo}`] || {},
      prod: state.deployments?.[`prod.${owner}.${repo}`] || {},
    },
  };

  let activeDragItem = null;
  let kbGrabItem = null;
  let kbTargetLaneIdx = 0;

  const boardWrap = el('div', { className: 'pipeline-board', role: 'region', 'aria-label': '5-Swimlane Release Pipeline Board' });
  const closePrZone = el(
    'div',
    {
      className: 'close-pr-dropzone',
      'data-lane': 'close_pr',
      hidden: true,
    },
    'Close / Archive PR Drop Zone — Drop Open PR card here to open confirmation dialog'
  );
  const gateToast = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

  function triggerDropAction(item, targetLane) {
    if (readOnly) return;
    const gate = evaluateDropGate(item, targetLane, {
      syncTrain: data.sync_train,
      leases: state.leases,
      owner,
      repo,
    });

    if (!gate.allowed) {
      gateToast.textContent = `Blocked: ${gate.reason}`;
      gateToast.hidden = false;
      announceAssertive(`Drop blocked on ${targetLane}: ${gate.reason}`);
      return;
    }

    gateToast.hidden = true;
    const reload = () => renderPipeline(container, params, { skipFetch: false });

    if (gate.action === 'merge_pr') {
      announcePolite(`Opened Merge Preview Drawer for PR #${item.index}.`);
      openMergePreviewDrawer({ owner, repo, pr: item, autoDeployDev: gate.autoDeployDev, onSuccess: reload });
    } else if (gate.action === 'close_pr') {
      openClosePrDialog({ owner, repo, pr: item, onSuccess: reload });
    } else if (gate.action === 'deploy_commit') {
      const envInfo = data.envs?.[gate.targetEnv] || {};
      const currentSha = envInfo.sha || '';
      const isRollback = Boolean(currentSha && currentSha !== item.sha && item.is_older_than_live);
      announcePolite(`Opened ${gate.targetEnv} confirmation drawer for commit ${item.short_sha || item.sha}.`);
      openPromotionDrawer({
        owner,
        repo,
        commit: item,
        targetEnv: gate.targetEnv,
        isRollback,
        currentSha,
        onSuccess: reload,
      });
    }
  }

  function renderLaneHighlight() {
    const laneEls = boardWrap.querySelectorAll('[data-lane]');
    laneEls.forEach((laneEl, idx) => {
      laneEl.classList.remove('drop-valid', 'drop-blocked');
      if (kbGrabItem && idx === kbTargetLaneIdx) {
        const laneId = laneEl.getAttribute('data-lane');
        const gate = evaluateDropGate(kbGrabItem, laneId, {
          syncTrain: data.sync_train,
          leases: state.leases,
          owner,
          repo,
        });
        laneEl.classList.add(gate.allowed ? 'drop-valid' : 'drop-blocked');
      }
    });
  }

  function attachKeyboardMove(cardEl, item, originLaneIdx) {
    cardEl.addEventListener('keydown', (e) => {
      if (e.target !== cardEl) return;
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        if (!kbGrabItem) {
          kbGrabItem = item;
          kbTargetLaneIdx = Math.min(originLaneIdx + 1, SWIMLANES.length - 1);
          cardEl.classList.add('is-kb-grabbed');
          const laneId = SWIMLANES[kbTargetLaneIdx].id;
          const gate = evaluateDropGate(item, laneId, { syncTrain: data.sync_train, leases: state.leases, owner, repo });
          announcePolite(
            `Grabbed ${item.type === 'pr' ? `PR #${item.index}` : `commit ${item.short_sha || item.sha}`}. Use Left/Right arrows to select lane. Target: ${laneId} (${gate.allowed ? 'valid' : gate.reason}). Press Enter to confirm or Esc to cancel.`
          );
          renderLaneHighlight();
        } else if (kbGrabItem === item) {
          const targetLaneId = SWIMLANES[kbTargetLaneIdx].id;
          kbGrabItem = null;
          cardEl.classList.remove('is-kb-grabbed');
          renderLaneHighlight();
          triggerDropAction(item, targetLaneId);
        }
      } else if (kbGrabItem === item && (e.key === 'ArrowRight' || e.key === 'ArrowLeft')) {
        e.preventDefault();
        const delta = e.key === 'ArrowRight' ? 1 : -1;
        kbTargetLaneIdx = (kbTargetLaneIdx + delta + SWIMLANES.length) % SWIMLANES.length;
        const laneId = SWIMLANES[kbTargetLaneIdx].id;
        const gate = evaluateDropGate(item, laneId, { syncTrain: data.sync_train, leases: state.leases, owner, repo });
        if (gate.allowed) {
          announcePolite(`Valid target lane: ${laneId}. Press Enter to open confirmation drawer.`);
        } else {
          announceAssertive(`Blocked lane ${laneId}: ${gate.reason}`);
        }
        renderLaneHighlight();
      } else if (kbGrabItem === item && e.key === 'Escape') {
        e.preventDefault();
        kbGrabItem = null;
        cardEl.classList.remove('is-kb-grabbed');
        renderLaneHighlight();
        announcePolite('Cancelled keyboard move.');
      }
    });
  }

  function buildPrCard(pr) {
    const item = { type: 'pr', ...pr };
    const ci = pr.ci || {};
    const popId = `pr-actions-${pr.index}`;
    const popover = el(
      'div',
      { id: popId, popover: 'auto', className: 'anchored-overlay' },
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => { hidePopoverElement(popover); openMergePreviewDrawer({ owner, repo, pr, autoDeployDev: false }); } }, 'View Diff & Merge -> main'),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => { hidePopoverElement(popover); triggerDropAction(item, 'dev'); } }, 'Merge & Auto-Deploy -> dev'),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: async () => { hidePopoverElement(popover); await api.reviewPull(owner, repo, pr.index, { event: 'APPROVED', body: 'Approved from Pipeline Board' }).catch(() => {}); announcePolite(`Approved PR #${pr.index}`); } }, 'Approve PR'),
      el('button', { type: 'button', className: 'btn btn-sm btn-danger', onClick: () => { hidePopoverElement(popover); openClosePrDialog({ owner, repo, pr }); } }, 'Close / Archive PR')
    );

    const menuBtn = el(
      'button',
      {
        type: 'button',
        className: 'btn btn-sm btn-ghost',
        popovertarget: popId,
        'aria-label': `Actions for PR #${pr.index}`,
        onClick: (e) => {
          e.stopPropagation();
          togglePopoverElement(popover);
        },
      },
      '⋯'
    );

    const card = el(
      'article',
      {
        className: 'pipeline-card',
        draggable: 'true',
        tabindex: '0',
        'data-card-type': 'pr',
        'data-pr-index': String(pr.index),
        'aria-label': `PR #${pr.index} ${pr.title}. Press Enter or Space to keyboard-move.`,
      },
      el('div', { className: 'flex-between' }, el('strong', {}, `PR #${pr.index}`), menuBtn),
      el('div', {}, pr.title),
      el('div', { className: 'muted', style: 'font-size:12px;' }, `@${pr.author || 'dev'} · ${pr.branch || 'feat'}`),
      el(
        'div',
        { className: 'flex-row' },
        statusBadge(ci.tests === 'fail' ? 'critical' : 'healthy', ci.tests === 'fail' ? 'Tests Fail' : 'Tests OK'),
        statusBadge((ci.trivy_critical ?? 0) > 0 ? 'critical' : 'healthy', `Trivy:${ci.trivy_critical ?? 0}`),
        pr.sync_train_id ? statusBadge('canary', `Train ${pr.sync_train_id}`) : null
      ),
      popover
    );

    card.addEventListener('dragstart', (e) => {
      activeDragItem = item;
      card.classList.add('is-dragging');
      closePrZone.hidden = false;
      e.dataTransfer?.setData?.('text/plain', JSON.stringify(item));
      announcePolite(`Grabbed PR #${pr.index}. Valid targets: main, dev, Close PR.`);
    });

    card.addEventListener('dragend', () => {
      activeDragItem = null;
      card.classList.remove('is-dragging');
      closePrZone.hidden = true;
      boardWrap.querySelectorAll('.swimlane').forEach((s) => s.classList.remove('drop-valid', 'drop-blocked'));
    });

    attachKeyboardMove(card, item, 0);
    return card;
  }

  function buildCommitCard(commit, originLaneIdx = 1) {
    const shortSha = commit.short_sha || String(commit.sha || '').slice(0, 7);
    const item = { type: 'commit', ...commit, short_sha: shortSha };
    const popId = `commit-actions-${shortSha}-${originLaneIdx}`;

    const popover = el(
      'div',
      { id: popId, popover: 'auto', className: 'anchored-overlay' },
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => { hidePopoverElement(popover); triggerDropAction(item, 'dev'); } }, 'Promote / Rollback -> dev'),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => { hidePopoverElement(popover); triggerDropAction(item, 'stage'); } }, 'Promote / Rollback -> stage'),
      el('button', { type: 'button', className: 'btn btn-sm btn-prod', onClick: () => { hidePopoverElement(popover); triggerDropAction(item, 'prod'); } }, 'Promote -> prod (HITL)'),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: async () => { hidePopoverElement(popover); await api.commitAction(owner, repo, commit.sha, 'revert', { reason: 'Operator revert' }).catch(() => {}); announcePolite(`Opened revert PR for ${shortSha}.`); } }, 'Revert Commit (PR)')
    );

    const menuBtn = el(
      'button',
      {
        type: 'button',
        className: 'btn btn-sm btn-ghost',
        popovertarget: popId,
        'aria-label': `Actions for commit ${shortSha}`,
        onClick: (e) => {
          e.stopPropagation();
          togglePopoverElement(popover);
        },
      },
      '⋯'
    );

    const card = el(
      'article',
      {
        className: 'pipeline-card',
        draggable: 'true',
        tabindex: '0',
        'data-card-type': 'commit',
        'data-commit-sha': commit.sha,
        'aria-label': `Commit ${shortSha} ${commit.message || ''}. Press Enter or Space to keyboard-move.`,
      },
      el('div', { className: 'flex-between' }, el('code', { style: 'font-weight:700;' }, shortSha), menuBtn),
      el('div', {}, commit.message || 'Release commit'),
      el(
        'div',
        { className: 'flex-row' },
        statusBadge(commit.cosign_verified === false ? 'critical' : 'healthy', commit.cosign_verified === false ? 'Cosign Fail' : 'Cosign OK'),
        statusBadge((commit.trivy_critical ?? 0) > 0 ? 'critical' : 'healthy', `Trivy:${commit.trivy_critical ?? 0}`),
        commit.has_db_migration || commit.touches_migrations ? statusBadge('drift', 'DB Mig Lock') : null
      ),
      popover
    );

    card.addEventListener('dragstart', (e) => {
      activeDragItem = item;
      card.classList.add('is-dragging');
      e.dataTransfer?.setData?.('text/plain', JSON.stringify(item));
      announcePolite(`Grabbed commit ${shortSha}. Valid targets: dev, stage, prod.`);
    });

    card.addEventListener('dragend', () => {
      activeDragItem = null;
      card.classList.remove('is-dragging');
      boardWrap.querySelectorAll('.swimlane').forEach((s) => s.classList.remove('drop-valid', 'drop-blocked'));
    });

    attachKeyboardMove(card, item, originLaneIdx);
    return card;
  }

  function wireLaneDrop(laneEl, laneId) {
    laneEl.addEventListener('dragover', (e) => {
      e.preventDefault();
      if (!activeDragItem) return;
      const gate = evaluateDropGate(activeDragItem, laneId, {
        syncTrain: data.sync_train,
        leases: state.leases,
        owner,
        repo,
      });
      laneEl.classList.toggle('drop-valid', gate.allowed);
      laneEl.classList.toggle('drop-blocked', !gate.allowed);
    });

    laneEl.addEventListener('dragleave', () => {
      laneEl.classList.remove('drop-valid', 'drop-blocked');
    });

    laneEl.addEventListener('drop', (e) => {
      e.preventDefault();
      laneEl.classList.remove('drop-valid', 'drop-blocked');
      let dropped = activeDragItem;
      if (!dropped && e.dataTransfer) {
        try {
          const raw = e.dataTransfer.getData('text/plain');
          if (raw) dropped = JSON.parse(raw);
        } catch {
          dropped = null;
        }
      }
      activeDragItem = null;
      closePrZone.hidden = true;
      if (dropped) {
        triggerDropAction(dropped, laneId);
      }
    });
  }

  wireLaneDrop(closePrZone, 'close_pr');

  // Build all 5 swimlanes
  SWIMLANES.forEach((lane, laneIdx) => {
    const laneEl = el(
      'section',
      {
        className: 'swimlane',
        'data-lane': lane.id,
        'aria-label': lane.title,
      },
      el(
        'div',
        { className: 'swimlane-header' },
        el('h2', { className: 'swimlane-title' }, lane.title),
        statusBadge(lane.badge, lane.id)
      )
    );

    if (lane.id === 'open_prs') {
      const prs = data.open_prs || [];
      if (prs.length === 0) {
        laneEl.appendChild(el('p', { className: 'muted' }, 'No open pull requests.'));
      } else {
        prs.forEach((pr) => laneEl.appendChild(buildPrCard(pr)));
      }
    } else if (lane.id === 'main') {
      const commits = data.main_commits || [];
      if (commits.length === 0) {
        laneEl.appendChild(el('p', { className: 'muted' }, 'No ready commits on main.'));
      } else {
        commits.forEach((c) => laneEl.appendChild(buildCommitCard(c, 1)));
      }
    } else {
      const envKey = lane.id;
      const liveUrl = getEnvServiceUrl(envKey, repo);
      const envState = data.envs?.[envKey] || {};
      laneEl.appendChild(
        el(
          'div',
          { className: 'card-subtle', style: 'font-size:12px;' },
          el('div', { className: 'muted' }, 'Live URL:'),
          el('a', { href: liveUrl, target: '_blank', rel: 'noopener noreferrer', className: 'mono', style: 'color:var(--status-dev-fg);word-break:break-all;' }, liveUrl)
        )
      );
      if (envState.sha) {
        laneEl.appendChild(
          buildCommitCard(
            {
              sha: envState.sha,
              short_sha: String(envState.sha).slice(0, 7),
              message: `Currently live in ${envKey}`,
              cosign_verified: envState.cosign_verified !== false,
              trivy_critical: envState.trivy_critical ?? 0,
            },
            laneIdx
          )
        );
      }
      laneEl.appendChild(
        el(
          'div',
          { className: 'drop-zone', 'data-dropzone': envKey },
          envKey === 'prod'
            ? 'Drop Signed SHA -> Opens HITL Confirm Drawer (Never Silent)'
            : `Drop ${envKey === 'dev' ? 'PR or SHA' : 'Commit SHA'} to deploy/rollback ${envKey}`
        )
      );
    }

    wireLaneDrop(laneEl, lane.id);
    boardWrap.appendChild(laneEl);
  });

  // A2A Sync Train Banner
  let trainBanner = null;
  if (data.sync_train) {
    const train = data.sync_train;
    const order = (train.topological_order || []).map((svc, idx) => `${idx + 1}. ${svc}`).join(' → ');
    const linkedPrs = (train.linked_prs || []).map((lp) =>
      statusBadge(lp.ci === 'pass' ? 'healthy' : 'critical', `${lp.repo} PR #${lp.pr_index} (${lp.ci || 'CI'})`)
    );

    trainBanner = el(
      'section',
      { className: 'callout callout-canary stack', 'aria-label': 'A2A Sync Train Banner', 'data-testid': 'a2a-sync-train-banner' },
      el(
        'div',
        { className: 'flex-between' },
        el('strong', {}, `A2A SYNC TRAIN ${train.train_id} ACTIVE — ${train.summary || 'Breaking OpenAPI Change Detected'}`),
        statusBadge('critical', 'Independent Merge Blocked')
      ),
      train.diff_summary ? el('div', { className: 'mono', style: 'font-size:12px;' }, `Diff: ${train.diff_summary}`) : null,
      el('div', { className: 'flex-row' }, ...linkedPrs),
      el('div', { className: 'secondary' }, `Topological Rollout Order: ${order || 'Computing...'}`),
      el(
        'div',
        { className: 'flex-row' },
        mutationButton('Merge & Promote Sync Train (Topological)', {
          className: 'btn btn-primary btn-sm',
          readOnly,
          onClick: async () => {
            try {
              await api.syncTrainAction(train.train_id, 'merge', { strategy: 'squash', reason: 'Topological sync train merge' });
              announcePolite(`Triggered topological merge for ${train.train_id}.`);
            } catch (err) {
              gateToast.textContent = err.message;
              gateToast.hidden = false;
            }
          },
        })
      )
    );
  }

  container.replaceChildren(
    el(
      'nav',
      { className: 'breadcrumb', 'aria-label': 'Breadcrumb' },
      el('a', { href: '/', onClick: (e) => { e.preventDefault(); router.navigate('/'); } }, 'Overview'),
      ' / ',
      el('span', {}, owner),
      ' / ',
      el('span', {}, repo),
      ' / Pipeline Board'
    ),
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, `${owner}/${repo} Pipeline Board`),
      el(
        'div',
        { className: 'flex-row' },
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/logs`) }, 'Open Logs'),
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/code?repo=${encodeURIComponent(`${owner}/${repo}`)}`) }, 'Open VS Code'),
        el('a', { href: getGiteaRepoUrl(owner, repo), target: '_blank', rel: 'noopener noreferrer', className: 'btn btn-sm' }, 'Gitea ↗')
      )
    ),
    trainBanner,
    el('p', { className: 'muted', style: 'margin:0;' }, 'Keyboard parity: Focus any PR or Commit card and press Enter/Space, use Left/Right arrows to pick a swimlane, then press Enter to open the Confirmation Drawer (Esc cancels).'),
    gateToast,
    boardWrap,
    closePrZone
  );
}
