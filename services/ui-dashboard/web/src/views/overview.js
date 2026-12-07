/**
 * Route `/` — Fleet Overview, Control Plane Self-Health Strip (7 aiops_health keys),
 * Polyglot A2A Dependency Graph (SVG + Accessible Table), and Repo Manager.
 */

import { api } from '../lib/api.js';
import { getCodeWorkspaceUrl, getEnvServiceUrl, getUiConfig, HEALTH_KEYS } from '../lib/config.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el, svgEl } from '../lib/sanitize.js';
import { announcePolite, safeCloseDialog, safeShowModal } from '../lib/a11y.js';
import { createModalDialog, mutationButton, responsiveTable, statusBadge } from '../components/ui.js';
import { openSecretsModal } from '../components/secrets-modal.js';
import { openPromptExecutionDrawer } from '../components/shell.js';

let selectedEnv = 'dev';
let graphViewMode = 'graph'; // 'graph' | 'table'
let repoFilter = 'all';
let repoSearch = '';
let cachedTopology = null;

function openCreateBlankRepoModal(readOnly) {
  const existing = document.getElementById('create-blank-repo-dialog');
  if (existing) existing.remove();

  const cfg = getUiConfig();
  let repoNameVal = '';
  let ownerVal = 'admin';

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'create-blank-repo-dialog',
    title: 'Create Blank Repository',
    lightDismiss: false,
    isDirty: () => repoNameVal.trim().length > 0,
    onClose: () => dialog.remove(),
  });

  const ownerInput = el('input', { id: 'cbr-owner', type: 'text', value: 'admin', required: true });
  const repoInput = el('input', {
    id: 'cbr-repo',
    type: 'text',
    pattern: '^[a-z0-9][a-z0-9-]{1,62}$',
    placeholder: 'billing-worker',
    required: true,
    autofocus: true,
  });
  const descInput = el('input', { id: 'cbr-desc', type: 'text', placeholder: 'Optional description' });
  const previewUrl = el('code', { className: 'muted' }, `https://{env}.${cfg.base_domain}/<repo>/`);
  const starterSelect = el(
    'select',
    { id: 'cbr-starter' },
    el('option', { value: 'none' }, 'None (Stay Blank)'),
    el('option', { value: 'go' }, 'Go (net/http + OTel)'),
    el('option', { value: 'node' }, 'Node 22 (Fastify + TS)'),
    el('option', { value: 'java' }, 'Java 21 (Spring Boot 3)'),
    el('option', { value: 'python' }, 'Python 3.12 (FastAPI)')
  );
  const errBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

  repoInput.addEventListener('input', () => {
    repoNameVal = repoInput.value.trim();
    previewUrl.textContent = `https://{env}.${cfg.base_domain}/${repoNameVal || '<repo>'}/`;
  });
  ownerInput.addEventListener('input', () => {
    ownerVal = ownerInput.value.trim();
  });

  const form = el(
    'form',
    {
      id: 'create-blank-repo-form',
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        if (readOnly) return;
        errBox.hidden = true;
        const initMode = form.querySelector('input[name="init_mode"]:checked')?.value || 'blank_minimal';
        try {
          await api.createBlankRepo({
            owner: ownerVal || 'admin',
            repo: repoNameVal,
            description: descInput.value.trim(),
            init_mode: initMode,
            starter_pack: starterSelect.value,
          });
          announcePolite(`Created blank repository ${ownerVal}/${repoNameVal}.`);
          safeCloseDialog(dialog, 'created');
          store.refreshSnapshot();
        } catch (err) {
          errBox.textContent = err.message;
          errBox.hidden = false;
        }
      },
    },
    errBox,
    el(
      'div',
      { className: 'callout callout-info' },
      'New blank repos start in state="blank" — SLO alerts, Synthetic Prober, and Drift checks stay paused until first active deploy.'
    ),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'cbr-owner' }, 'Owner'), ownerInput),
    el(
      'div',
      { className: 'field-group' },
      el('label', { className: 'field-label', for: 'cbr-repo' }, 'Repository Name'),
      repoInput,
      el('span', { className: 'field-hint' }, 'Future Ingress URL: ', previewUrl)
    ),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'cbr-desc' }, 'Description'), descInput),
    el(
      'fieldset',
      { className: 'card-subtle stack' },
      el('legend', { className: 'field-label' }, 'Initialization Mode'),
      el(
        'label',
        { className: 'flex-row' },
        el('input', { type: 'radio', name: 'init_mode', value: 'blank_minimal', checked: true }),
        el('span', {}, 'blank_minimal (Recommended — seeds README.md on main for VS Code & Prompt-to-PR)')
      ),
      el(
        'label',
        { className: 'flex-row' },
        el('input', { type: 'radio', name: 'init_mode', value: 'blank_empty' }),
        el('span', {}, 'blank_empty (Completely empty bare Git repository)')
      )
    ),
    el(
      'div',
      { className: 'field-group' },
      el('label', { className: 'field-label', for: 'cbr-starter' }, 'Optional Starter Pack'),
      starterSelect
    )
  );

  bodyEl.appendChild(form);
  footerEl.append(
    el('button', { type: 'button', className: 'btn', onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel'),
    el('button', { type: 'submit', form: 'create-blank-repo-form', className: 'btn btn-primary', 'aria-disabled': readOnly ? 'true' : null }, 'Create Blank Repo')
  );

  document.body.appendChild(dialog);
  safeShowModal(dialog);
}

function openAddExistingRepoModal(readOnly) {
  const existing = document.getElementById('add-existing-repo-dialog');
  if (existing) existing.remove();

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'add-existing-repo-dialog',
    title: 'Add Existing Gitea Repository',
    lightDismiss: false,
    onClose: () => dialog.remove(),
  });

  const listWrap = el('div', { className: 'stack' }, el('p', { className: 'muted' }, 'Discovering unmanaged Gitea repositories...'));
  const autoScaffoldCheck = el('input', { id: 'aer-scaffold', type: 'checkbox', checked: true });
  const errBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

  bodyEl.append(
    errBox,
    el(
      'label',
      { className: 'flex-row', style: 'margin-bottom:12px;' },
      autoScaffoldCheck,
      el('span', {}, 'Auto-open starter scaffold PR if .aiops.yaml or Kaniko CI workflow is missing')
    ),
    listWrap
  );
  footerEl.appendChild(
    el('button', { type: 'button', className: 'btn', onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Close')
  );

  document.body.appendChild(dialog);
  safeShowModal(dialog);

  api
    .discoverRepos()
    .then(({ data }) => {
      const repos = data?.repos || [];
      if (repos.length === 0) {
        listWrap.replaceChildren(el('div', { className: 'callout' }, 'All Gitea repositories are already managed by AIOps.'));
        return;
      }
      listWrap.replaceChildren(
        ...repos.map((r) =>
          el(
            'div',
            { className: 'card-subtle flex-between' },
            el(
              'div',
              {},
              el('strong', {}, `${r.owner}/${r.repo}`),
              el(
                'div',
                { className: 'muted', style: 'font-size:12px;' },
                `.aiops.yaml: ${r.has_aiops_yaml ? '✓' : 'Missing'} · CI: ${r.has_ci_workflow ? '✓' : 'Missing'} · OpenAPI: ${r.has_openapi ? '✓' : 'Missing'}`
              )
            ),
            mutationButton('Add Repo', {
              className: 'btn btn-primary btn-sm',
              readOnly,
              onClick: async () => {
                try {
                  await api.addExistingRepo({
                    owner: r.owner,
                    repo: r.repo,
                    auto_scaffold_pr: autoScaffoldCheck.checked,
                  });
                  announcePolite(`Added existing repo ${r.owner}/${r.repo}.`);
                  safeCloseDialog(dialog, 'added');
                  store.refreshSnapshot();
                } catch (err) {
                  errBox.textContent = err.message;
                  errBox.hidden = false;
                }
              },
            })
          )
        )
      );
    })
    .catch((err) => {
      listWrap.replaceChildren(el('div', { className: 'callout callout-danger', role: 'alert' }, err.message));
    });
}

function openRemoveRepoModal(repoObj, readOnly) {
  const existing = document.getElementById('remove-repo-dialog');
  if (existing) existing.remove();

  const fullName = `${repoObj.owner}/${repoObj.repo}`;
  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'remove-repo-dialog',
    title: `Remove Repository — ${fullName}`,
    lightDismiss: false,
    onClose: () => dialog.remove(),
  });

  let teardown = false;
  const confirmInput = el('input', {
    id: 'remove-confirm-input',
    type: 'text',
    placeholder: fullName,
    autocomplete: 'off',
  });
  const confirmWrap = el(
    'div',
    { className: 'field-group', hidden: true },
    el('label', { className: 'field-label', for: 'remove-confirm-input' }, `Type ${fullName} to confirm Full Teardown`),
    confirmInput
  );
  const submitBtn = el('button', { type: 'submit', form: 'remove-repo-form', className: 'btn btn-danger' }, 'Detach Repository');
  const errBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

  function updateSubmitState() {
    submitBtn.textContent = teardown ? 'Detach & Teardown' : 'Soft Detach Repository';
    confirmWrap.hidden = !teardown;
    const blocked = readOnly || (teardown && confirmInput.value.trim() !== fullName);
    submitBtn.setAttribute('aria-disabled', blocked ? 'true' : 'false');
    submitBtn.disabled = blocked;
  }

  confirmInput.addEventListener('input', updateSubmitState);

  const form = el(
    'form',
    {
      id: 'remove-repo-form',
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        if (readOnly) return;
        if (teardown && confirmInput.value.trim() !== fullName) return;
        try {
          await api.removeRepo(repoObj.owner, repoObj.repo, teardown);
          announcePolite(
            teardown
              ? `Teardown initiated for ${fullName}; prod teardown queued for HITL approval.`
              : `Soft-detached ${fullName}. Live workloads preserved.`
          );
          safeCloseDialog(dialog, 'removed');
          store.refreshSnapshot();
        } catch (err) {
          errBox.textContent = err.message;
          errBox.hidden = false;
        }
      },
    },
    errBox,
    el(
      'fieldset',
      { className: 'stack', style: 'border:0;padding:0;margin:0;' },
      el('legend', { className: 'field-label' }, 'Removal Mode'),
      el(
        'label',
        { className: 'card-subtle flex-row' },
        el('input', {
          type: 'radio',
          name: 'remove_mode',
          value: 'soft',
          checked: true,
          onChange: () => {
            teardown = false;
            updateSubmitState();
          },
        }),
        el('span', {}, el('strong', {}, 'Soft Detach (Default): '), 'Removes Gitea webhook & watchers, sets state="detached". All live K8s workloads remain untouched.')
      ),
      el(
        'label',
        { className: 'card-subtle flex-row' },
        el('input', {
          type: 'radio',
          name: 'remove_mode',
          value: 'teardown',
          onChange: () => {
            teardown = true;
            updateSubmitState();
          },
        }),
        el('span', {}, el('strong', {}, 'Full Teardown (Destructive): '), 'Deletes dev & stage workloads and queues Authenticated HITL Approval (15m TTL) before deleting prod.')
      )
    ),
    confirmWrap
  );

  bodyEl.appendChild(form);
  // Destructive modal: autofocus on safe Cancel button!
  footerEl.append(
    el('button', { type: 'button', className: 'btn', autofocus: true, onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel'),
    submitBtn
  );

  updateSubmitState();
  document.body.appendChild(dialog);
  safeShowModal(dialog);
}

function renderTopologySection(state, container) {
  const topology = cachedTopology || {
    env: selectedEnv,
    nodes: state.repos.filter((r) => r.state === 'active').map((r) => ({
      owner: r.owner,
      repo: r.repo,
      language: r.language || 'service',
      sha: state.deployments[`${selectedEnv}.${r.owner}.${r.repo}`]?.sha || '—',
      state: r.state,
      contract_violations: r.contract_violations || 0,
      netpol_synced: true,
      sync_train_id: r.sync_train_id || '',
    })),
    edges: [],
  };

  const controls = el(
    'div',
    { className: 'flex-between' },
    el(
      'div',
      { className: 'flex-row' },
      el('h2', { className: 'section-heading', style: 'margin:0;' }, 'Polyglot A2A Dependency & Traffic Graph'),
      ...['dev', 'stage', 'prod'].map((env) =>
        el(
          'button',
          {
            type: 'button',
            className: `btn btn-sm ${selectedEnv === env ? 'btn-primary' : ''}`,
            'aria-pressed': selectedEnv === env ? 'true' : 'false',
            onClick: async () => {
              selectedEnv = env;
              try {
                const res = await api.getTopology(env);
                if (res?.data) cachedTopology = res.data;
              } catch {
                // Keep snapshot-derived topology
              }
              renderOverview(container, { skipFetch: true });
            },
          },
          env
        )
      )
    ),
    el(
      'div',
      { className: 'flex-row' },
      el(
        'button',
        {
          type: 'button',
          className: `btn btn-sm ${graphViewMode === 'graph' ? 'btn-primary' : ''}`,
          'aria-pressed': graphViewMode === 'graph' ? 'true' : 'false',
          onClick: () => {
            graphViewMode = 'graph';
            renderOverview(container, { skipFetch: true });
          },
        },
        'Graph View'
      ),
      el(
        'button',
        {
          type: 'button',
          className: `btn btn-sm ${graphViewMode === 'table' ? 'btn-primary' : ''}`,
          'aria-pressed': graphViewMode === 'table' ? 'true' : 'false',
          onClick: () => {
            graphViewMode = 'table';
            renderOverview(container, { skipFetch: true });
          },
        },
        'Table View'
      ),
      el(
        'button',
        {
          type: 'button',
          className: 'btn btn-sm',
          onClick: () => router.navigate('/grafana?uid=aiops-network-traffic'),
        },
        'Open Network Graph in Grafana'
      )
    )
  );

  let visual;
  if (graphViewMode === 'table') {
    const edgeRows =
      topology.edges.length > 0
        ? topology.edges
        : topology.nodes.map((n) => ({
            from: 'traefik-gateway',
            to: n.repo,
            rps: n.rps ?? '—',
            p99_ms: n.p99_ms ?? '—',
            error_rate: 0,
            timeout_budget_ok: true,
            netpol_allowed: n.netpol_synced !== false,
            contract_violations: n.contract_violations ?? 0,
          }));

    visual = responsiveTable({
      id: 'topology-table',
      caption: `Polyglot A2A Dependency Graph table for ${selectedEnv}`,
      columns: [
        { key: 'from', label: 'Upstream' },
        { key: 'to', label: 'Downstream' },
        { key: 'rps', label: 'RPS', numeric: true },
        { key: 'p99_ms', label: 'p99 (ms)', numeric: true },
        { key: 'timeout_budget_ok', label: 'Timeout Budget', render: (r) => (r.timeout_budget_ok !== false ? statusBadge('healthy', 'OK') : statusBadge('critical', 'Blocked')) },
        { key: 'netpol_allowed', label: 'NetworkPolicy', render: (r) => (r.netpol_allowed !== false ? statusBadge('healthy', 'Synced') : statusBadge('drift', 'Pending')) },
      ],
      rows: edgeRows,
    });
  } else {
    const nodes = topology.nodes.slice(0, 8);
    const svg = svgEl(
      'svg',
      {
        class: 'topology-svg',
        viewBox: '0 0 880 240',
        role: 'img',
        'aria-label': `Polyglot service dependency graph for ${selectedEnv} environment`,
      },
      svgEl('title', {}, `Polyglot service dependency graph (${selectedEnv})`),
      svgEl('rect', { x: '20', y: '85', width: '150', height: '66', rx: '8', fill: '#1b2029', stroke: '#38bdf8', 'stroke-width': '1.5' }),
      svgEl('text', { x: '95', y: '112', fill: '#f8fafc', 'font-size': '12', 'text-anchor': 'middle', 'font-weight': '700' }, 'Traefik Gateway'),
      svgEl('text', { x: '95', y: '132', fill: '#94a3b8', 'font-size': '10', 'text-anchor': 'middle' }, `/${selectedEnv}/<repo>/`)
    );

    nodes.forEach((n, idx) => {
      const col = idx < 2 ? 1 : 2;
      const row = idx % 2;
      const x = col === 1 ? 260 : 560;
      const y = row === 0 ? 28 : 134;
      const stroke = n.contract_violations > 0 ? '#f97316' : n.sync_train_id ? '#06b6d4' : '#10b981';

      svg.appendChild(
        svgEl('line', {
          x1: col === 1 ? '170' : '460',
          y1: '118',
          x2: String(x),
          y2: String(y + 34),
          stroke: '#64748b',
          'stroke-width': '1.5',
        })
      );

      const g = svgEl('g', { style: 'cursor:pointer;' });
      g.addEventListener('click', () => router.navigate(`/repos/${encodeURIComponent(n.owner)}/${encodeURIComponent(n.repo)}/pipeline`));
      g.append(
        svgEl('rect', { x: String(x), y: String(y), width: '210', height: '72', rx: '8', fill: '#111318', stroke, 'stroke-width': '1.5' }),
        svgEl('text', { x: String(x + 12), y: String(y + 24), fill: '#f8fafc', 'font-size': '12', 'font-weight': '700' }, n.repo),
        svgEl('text', { x: String(x + 12), y: String(y + 44), fill: '#cbd5e1', 'font-size': '10' }, `${n.language || 'svc'} · sha:${String(n.sha || '—').slice(0, 7)}`),
        svgEl('text', { x: String(x + 12), y: String(y + 60), fill: '#94a3b8', 'font-size': '10' }, `CV: ${n.contract_violations || 0} · NetPol: ✓`)
      );
      svg.appendChild(g);
    });

    visual = el(
      'div',
      { className: 'stack' },
      svg,
      el(
        'div',
        { className: 'flex-row muted', style: 'font-size:12px;' },
        statusBadge('healthy', 'Timeout Budget OK'),
        statusBadge('critical', 'Retry-Storm Blocked'),
        statusBadge('canary', 'Linked A2A Sync Train')
      )
    );
  }

  return el('section', { className: 'card stack' }, controls, visual);
}

export function renderOverview(container, { skipFetch = false } = {}) {
  const state = store.getState();
  const cfg = getUiConfig();
  const readOnly = store.isReadOnlyDegraded();

  if (!skipFetch && !cachedTopology) {
    api
      .getTopology(selectedEnv)
      .then((res) => {
        if (res?.data) {
          cachedTopology = res.data;
          if (router.current.name === 'overview') {
            renderOverview(container, { skipFetch: true });
          }
        }
      })
      .catch(() => {});
  }

  // 1. Self-Health Strip (ALL 7 aiops_health keys)
  const healthPills = HEALTH_KEYS.map(({ key, label }) => {
    const info = state.health?.[key];
    const status = info?.status || 'healthy';
    const badgeKind =
      status === 'unreachable' || status === 'critical'
        ? 'critical'
        : status === 'degraded' || status === 'warning'
        ? 'drift'
        : 'healthy';
    const detail = info?.detail || info?.summary || (status === 'healthy' ? 'OK' : status);
    return el(
      'div',
      { className: 'health-pill', 'data-health-key': key },
      statusBadge(badgeKind, label),
      el('span', { className: 'muted tabular-nums' }, detail)
    );
  });

  const healthSection = el(
    'section',
    { className: 'card stack', 'aria-label': 'Platform Self-Health Strip' },
    el(
      'div',
      { className: 'flex-between' },
      el('h2', { className: 'section-heading', style: 'margin:0;' }, 'Platform Self-Health Strip'),
      el(
        'div',
        { className: 'flex-row' },
        statusBadge('canary', `Sync Trains: ${state.sync_trains.length}`),
        statusBadge('prod', `Prod HITL: ${state.approvals.length}`)
      )
    ),
    el('div', { className: 'health-strip' }, ...healthPills)
  );

  // 2. Filtered Managed Repos
  const visibleRepos = state.repos.filter((r) => {
    if (repoFilter !== 'all' && r.state !== repoFilter) return false;
    if (repoSearch) {
      const q = repoSearch.toLowerCase();
      if (!r.repo.toLowerCase().includes(q) && !r.owner.toLowerCase().includes(q)) return false;
    }
    return true;
  });

  const searchInput = el('input', {
    type: 'search',
    'aria-label': 'Search managed repositories',
    placeholder: 'Search repos...',
    value: repoSearch,
    onInput: (e) => {
      repoSearch = e.target.value;
      renderOverview(container, { skipFetch: true });
    },
  });

  const repoCards = visibleRepos.map((r) => {
    const isBlankOrDetached = r.state === 'blank' || r.state === 'detached';
    if (isBlankOrDetached) {
      return el(
        'article',
        { className: 'card stack', 'data-repo-state': r.state },
        el(
          'div',
          { className: 'flex-between' },
          el('div', {}, el('h3', { className: 'sub-heading', style: 'margin:0;' }, `${r.repo} (${r.owner})`)),
          statusBadge(r.state, r.state === 'blank' ? 'Blank (Paused)' : 'Detached')
        ),
        el(
          'p',
          { className: 'secondary', style: 'margin:0;' },
          r.state === 'blank'
            ? `Blank Repo (${r.init_mode || 'blank_minimal'}) — SLO, Synthetic Prober & Drift Detection: Paused / N/A (0 alarms).`
            : 'Detached Repo — Webhook and watchers removed; SLO, Prober & Drift: Paused / N/A.'
        ),
        el(
          'div',
          { className: 'flex-row' },
          el(
            'button',
            {
              type: 'button',
              className: 'btn btn-primary btn-sm',
              onClick: () => router.navigate(`/code?repo=${encodeURIComponent(`${r.owner}/${r.repo}`)}`),
            },
            'Open in VS Code'
          ),
          r.state === 'blank'
            ? mutationButton('Prompt to Scaffold', {
                className: 'btn btn-sm',
                readOnly,
                onClick: () =>
                  openPromptExecutionDrawer({
                    prompt: `Scaffold service with /readyz and .aiops.yaml for ${r.repo}`,
                    owner: r.owner,
                    repo: r.repo,
                    env: 'dev',
                  }),
              })
            : null,
          mutationButton('Remove', {
            className: 'btn btn-sm btn-ghost',
            readOnly,
            onClick: () => openRemoveRepoModal(r, readOnly),
          })
        )
      );
    }

    const envRows = ['dev', 'stage', 'prod'].map((env) => {
      const dep = state.deployments?.[`${env}.${r.owner}.${r.repo}`] || {};
      const url = getEnvServiceUrl(env, r.repo);
      return el(
        'div',
        { className: 'flex-between', style: 'font-size:12px;' },
        el(
          'div',
          { className: 'flex-row' },
          statusBadge(env, env.toUpperCase()),
          el('code', { className: 'tabular-nums' }, dep.sha ? String(dep.sha).slice(0, 7) : '—')
        ),
        el(
          'a',
          {
            href: url,
            target: '_blank',
            rel: 'noopener noreferrer',
            className: 'mono',
            style: 'color:var(--status-dev-fg);text-decoration:none;',
          },
          url
        )
      );
    });

    return el(
      'article',
      { className: 'card stack', 'data-repo-state': r.state },
      el(
        'div',
        { className: 'flex-between' },
        el('h3', { className: 'sub-heading', style: 'margin:0;' }, `${r.repo} (${r.owner})`),
        el(
          'div',
          { className: 'flex-row' },
          r.language ? el('span', { className: 'domain-chip' }, r.language) : null,
          statusBadge(r.state || 'active', r.state === 'configured' ? 'Configured' : 'Active')
        )
      ),
      el('div', { className: 'stack', style: 'gap:6px;' }, ...envRows),
      el(
        'div',
        { className: 'flex-row' },
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-primary btn-sm',
            onClick: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/pipeline`),
          },
          'Pipeline Board'
        ),
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            onClick: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/logs`),
          },
          'Logs'
        ),
        el(
          'a',
          {
            href: getCodeWorkspaceUrl(r.owner, r.repo),
            className: 'btn btn-sm',
            onClick: (e) => {
              e.preventDefault();
              router.navigate(`/code?repo=${encodeURIComponent(`${r.owner}/${r.repo}`)}`);
            },
          },
          'VS Code'
        ),
        mutationButton('Secrets', {
          className: 'btn btn-sm',
          readOnly,
          onClick: () => openSecretsModal({ owner: r.owner, repo: r.repo, env: 'dev', readOnly }),
        }),
        mutationButton('Remove', {
          className: 'btn btn-sm btn-ghost',
          readOnly,
          onClick: () => openRemoveRepoModal(r, readOnly),
        })
      )
    );
  });

  const reposSection = el(
    'section',
    { className: 'stack' },
    el(
      'div',
      { className: 'flex-between' },
      el('h2', { className: 'section-heading', style: 'margin:0;' }, `Managed Repositories (${state.repos.length})`),
      el(
        'div',
        { className: 'flex-row' },
        mutationButton('+ Add Existing Repo', {
          className: 'btn btn-sm',
          readOnly,
          onClick: () => openAddExistingRepoModal(readOnly),
        }),
        mutationButton('+ Create Blank Repo', {
          className: 'btn btn-primary btn-sm',
          readOnly,
          onClick: () => openCreateBlankRepoModal(readOnly),
        })
      )
    ),
    el(
      'div',
      { className: 'flex-row' },
      searchInput,
      ...['all', 'active', 'configured', 'blank', 'detached'].map((f) =>
        el(
          'button',
          {
            type: 'button',
            className: `btn btn-sm ${repoFilter === f ? 'btn-primary' : ''}`,
            'aria-pressed': repoFilter === f ? 'true' : 'false',
            onClick: () => {
              repoFilter = f;
              renderOverview(container, { skipFetch: true });
            },
          },
          f.charAt(0).toUpperCase() + f.slice(1)
        )
      )
    ),
    repoCards.length > 0
      ? el('div', { className: 'grid-2' }, ...repoCards)
      : el('div', { className: 'callout' }, 'No managed repositories match the active filter.')
  );

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, 'Overview & Control Plane Self-Health'),
      el('span', { className: 'domain-chip' }, `Domain: ${cfg.base_domain} · Profile: ${cfg.profile.toUpperCase()}`)
    ),
    healthSection,
    renderTopologySection(state, container),
    reposSection
  );
}
