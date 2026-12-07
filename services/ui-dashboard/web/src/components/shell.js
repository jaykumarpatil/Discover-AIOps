/**
 * Persistent Global Application Shell:
 * - Top Bar with dynamic AIOPS_BASE_DOMAIN, env counts, Cmd+K trigger, SSE status, BFF Session Auth
 * - Independent Dead-Man's Switch crimson role="alert" banner (above <main>, never inside inert!)
 * - Left Nav Rail (desktop persistent, mobile slide-in drawer)
 * - Global Prompt-to-Change Bar + Dual-Mode Execution Drawer (<dialog>)
 * - Cmd+K Command Palette (<dialog closedby="any"> with combobox + listbox)
 * - BFF Auth Session <dialog> (HttpOnly cookie; ZERO localStorage/sessionStorage token storage)
 */

import { api } from '../lib/api.js';
import { getUiConfig } from '../lib/config.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el } from '../lib/sanitize.js';
import { announcePolite, safeCloseDialog, safeShowModal } from '../lib/a11y.js';
import { codeDiffViewer, createModalDialog, statusBadge } from './ui.js';

export function openAuthSessionDialog() {
  const existing = document.getElementById('auth-session-dialog');
  if (existing) existing.remove();

  const state = store.getState();
  let errorText = '';

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'auth-session-dialog',
    title: 'Operator BFF Session Authentication',
    lightDismiss: false,
    onClose: () => dialog.remove(),
  });

  const opInput = el('input', {
    id: 'auth-operator-id',
    type: 'text',
    value: state.auth.operatorId || '',
    placeholder: 'e.g. jay',
    autocomplete: 'username',
    required: true,
    autofocus: true,
  });

  const tokenInput = el('input', {
    id: 'auth-bearer-token',
    type: 'password',
    placeholder: 'Operator Bearer token',
    autocomplete: 'off',
    required: true,
  });

  const errorBox = el('div', { className: 'callout callout-danger', role: 'alert', hidden: true });

  const form = el(
    'form',
    {
      className: 'stack',
      onSubmit: async (e) => {
        e.preventDefault();
        errorText = '';
        errorBox.hidden = true;
        const operator_id = opInput.value.trim();
        let token = tokenInput.value;
        if (!operator_id || !token) return;
        try {
          const { data } = await api.createSession({ operator_id, token });
          token = '';
          tokenInput.value = '';
          store.setAuth({
            authenticated: true,
            operatorId: data?.operator_id || operator_id,
          });
          announcePolite(`Authenticated as operator ${operator_id} via HttpOnly BFF session cookie.`);
          safeCloseDialog(dialog, 'authenticated');
        } catch (err) {
          tokenInput.value = '';
          errorText = err.message || 'Authentication failed.';
          errorBox.textContent = errorText;
          errorBox.hidden = false;
        }
      },
    },
    el(
      'p',
      { className: 'secondary' },
      'Signs into services/ui-dashboard BFF via POST /api/v1/auth/session, setting a hardened HttpOnly __Host-aiops_session cookie. Tokens are never written to localStorage or sessionStorage.'
    ),
    errorBox,
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'auth-operator-id' }, 'X-Operator-ID'), opInput),
    el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'auth-bearer-token' }, 'Operator Bearer Token'), tokenInput),
    el(
      'div',
      { className: 'flex-row' },
      el('button', { type: 'submit', className: 'btn btn-primary' }, 'Establish BFF Session'),
      state.auth.authenticated
        ? el(
            'button',
            {
              type: 'button',
              className: 'btn btn-danger',
              onClick: async () => {
                try {
                  await api.deleteSession();
                } catch {
                  // Ignore logout errors
                }
                store.setAuth({ authenticated: false, operatorId: 'operator' });
                announcePolite('Signed out of BFF session.');
                safeCloseDialog(dialog, 'logout');
              },
            },
            'Sign Out'
          )
        : null
    )
  );

  bodyEl.appendChild(form);
  footerEl.appendChild(
    el('button', { type: 'button', className: 'btn', onClick: () => safeCloseDialog(dialog, 'cancel') }, 'Cancel')
  );

  document.body.appendChild(dialog);
  safeShowModal(dialog);
  return dialog;
}

export function openPromptExecutionDrawer({ prompt, owner, repo, env }) {
  const existing = document.getElementById('prompt-exec-dialog');
  if (existing) existing.remove();

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'prompt-exec-dialog',
    title: `Prompt-to-Change Execution (${env})`,
    lightDismiss: false,
    onClose: () => {
      unsubStep();
      dialog.remove();
    },
  });

  const stepsList = el('ul', { className: 'stack', style: 'padding-left:18px;margin:0;' });
  const resultArea = el('div', { className: 'stack', style: 'margin-top:12px;' });
  const modePill = el('div', { className: 'flex-row' }, statusBadge('canary', 'Routing Intent via ADK...'));

  bodyEl.append(
    el('div', { className: 'card-subtle' }, el('strong', {}, 'Instruction: '), el('span', {}, prompt)),
    el('div', { style: 'margin:12px 0;' }, modePill),
    el('h2', { className: 'sub-heading' }, 'Live ADK Execution Steps'),
    stepsList,
    resultArea
  );

  footerEl.appendChild(
    el('button', { type: 'button', className: 'btn', onClick: () => safeCloseDialog(dialog, 'close') }, 'Close')
  );

  let runId = null;
  const unsubStep = store.onEvent('prompt.step', (evt) => {
    if (runId && evt?.run_id && evt.run_id !== runId) return;
    stepsList.appendChild(el('li', {}, `${evt.step || evt.message || 'Step completed'}`));
  });

  document.body.appendChild(dialog);
  safeShowModal(dialog);

  api
    .submitPrompt({ prompt, owner, repo, env })
    .then(({ data }) => {
      runId = data?.run_id || 'RUN-LOCAL';
      const intent = data?.intent || (env === 'prod' ? 'live_ops' : 'code_change');
      modePill.replaceChildren(
        intent === 'code_change'
          ? statusBadge('dev', 'Path A: Pure-API Code-Change Agent (RepoPROpener ONLY · Zero K8s RBAC)')
          : statusBadge(env === 'prod' ? 'prod' : 'stage', 'Path B: Live Ops Planner + Deterministic Policy Gate')
      );
      stepsList.appendChild(el('li', {}, `Run ${runId} started (intent: ${intent}).`));

      if (intent === 'code_change') {
        resultArea.append(
          codeDiffViewer({
            label: 'Proposed ADK Code Change Diff',
            files: data?.diff_files || [
              {
                path: `${repo || 'service'}/patch.diff`,
                original: '// Existing implementation',
                modified: `// Proposed change for: ${prompt}`,
              },
            ],
          }),
          el(
            'div',
            { className: 'flex-row' },
            owner && repo
              ? el(
                  'button',
                  {
                    type: 'button',
                    className: 'btn btn-primary btn-sm',
                    onClick: () => {
                      safeCloseDialog(dialog, 'nav');
                      router.navigate(`/repos/${owner}/${repo}/pipeline`);
                    },
                  },
                  'Open in Pipeline Board'
                )
              : null,
            el(
              'button',
              {
                type: 'button',
                className: 'btn btn-sm',
                onClick: () => {
                  safeCloseDialog(dialog, 'nav');
                  router.navigate(owner && repo ? `/code?repo=${encodeURIComponent(`${owner}/${repo}`)}` : '/code');
                },
              },
              'Edit in VS Code (/code)'
            )
          )
        );
      } else if (env === 'prod') {
        resultArea.appendChild(
          el(
            'div',
            { className: 'callout callout-prod' },
            el('strong', {}, 'Production HITL Approval Queued (15m TTL)'),
            el('p', {}, 'Live Ops mutations in prod never execute silently. Review and approve from /prod.')
          )
        );
      }
    })
    .catch((err) => {
      modePill.replaceChildren(statusBadge('critical', `Error: ${err.code || 'PROMPT_FAILED'}`));
      resultArea.appendChild(el('div', { className: 'callout callout-danger', role: 'alert' }, err.message));
    });

  return dialog;
}

export function openCommandPalette() {
  const existing = document.getElementById('cmd-palette');
  if (existing) {
    safeShowModal(existing);
    return existing;
  }

  const state = store.getState();
  const cfg = getUiConfig();

  const commands = [
    { id: 'cmd-home', group: 'Navigate', label: 'Go to / — Fleet Overview & Self-Health', shortcut: 'g h', run: () => router.navigate('/') },
    { id: 'cmd-dev', group: 'Navigate', label: 'Go to /dev — Dev Console (LM Studio Qwen 4)', shortcut: 'g d', run: () => router.navigate('/dev') },
    { id: 'cmd-stage', group: 'Navigate', label: 'Go to /stage — Stage Console (Google Gemini)', shortcut: 'g s', run: () => router.navigate('/stage') },
    { id: 'cmd-prod', group: 'Navigate', label: `Go to /prod — Production Console (${state.approvals.length} pending HITL)`, shortcut: 'g p', run: () => router.navigate('/prod') },
    { id: 'cmd-incidents', group: 'Navigate', label: 'Go to /incidents — Causal RCA & Human Feedback', shortcut: 'g i', run: () => router.navigate('/incidents') },
    { id: 'cmd-reports', group: 'Navigate', label: 'Go to /reports — Deterministic Executive Reports', shortcut: 'g r', run: () => router.navigate('/reports') },
    { id: 'cmd-evals', group: 'Navigate', label: 'Go to /evals — AI Eval Scoreboard (Qwen 4 vs Gemini)', shortcut: 'g e', run: () => router.navigate('/evals') },
    { id: 'cmd-code', group: 'Navigate', label: 'Go to /code — Embedded Dark Mode VS Code', shortcut: 'g c', run: () => router.navigate('/code') },
    { id: 'cmd-grafana', group: 'Navigate', label: 'Go to /grafana — Embedded Dark Mode Grafana OSS', shortcut: 'g g', run: () => router.navigate('/grafana') },
    {
      id: 'cmd-mcp',
      group: 'Actions',
      label: `Copy Read-Only SRE MCP URL (${cfg.mcp_url})`,
      shortcut: 'MCP',
      run: () => {
        navigator.clipboard?.writeText?.(cfg.mcp_url).catch(() => {});
        announcePolite(`Copied MCP URL ${cfg.mcp_url} to clipboard.`);
      },
    },
    {
      id: 'cmd-telepresence',
      group: 'Actions',
      label: 'Jump to Telepresence Intercepts (dev / stage only)',
      shortcut: 'dev/stage',
      run: () => router.navigate('/stage'),
    },
    {
      id: 'cmd-chaos',
      group: 'Actions',
      label: 'Inject Controlled Chaos Fault (dev / stage only)',
      shortcut: 'dev/stage',
      run: () => router.navigate('/dev'),
    },
  ];

  for (const r of state.repos) {
    commands.push({
      id: `cmd-pipe-${r.owner}-${r.repo}`,
      group: 'Repositories',
      label: `${r.owner}/${r.repo} — Pipeline Board`,
      shortcut: 'Board',
      run: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/pipeline`),
    });
    commands.push({
      id: `cmd-logs-${r.owner}-${r.repo}`,
      group: 'Repositories',
      label: `${r.owner}/${r.repo} — Isolated Logs`,
      shortcut: 'Logs',
      run: () => router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/logs`),
    });
  }

  let filtered = [...commands];
  let activeIndex = 0;

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'cmd-palette',
    title: 'Command Palette',
    lightDismiss: true,
    onClose: () => dialog.remove(),
  });

  const listbox = el('ul', { id: 'cmd-results', className: 'cmd-results', role: 'listbox', 'aria-label': 'Matching commands' });
  const searchInput = el('input', {
    id: 'cmd-search-input',
    type: 'search',
    role: 'combobox',
    'aria-expanded': 'true',
    'aria-controls': 'cmd-results',
    'aria-label': 'Type a command, repo, route, or incident ID',
    placeholder: 'Type a command, repo, route, or incident ID...',
    style: 'width:100%;',
    autofocus: true,
  });

  function renderOptions() {
    listbox.replaceChildren();
    if (filtered.length === 0) {
      listbox.appendChild(el('li', { className: 'muted', style: 'padding:8px;' }, 'No matching commands.'));
      searchInput.removeAttribute('aria-activedescendant');
      return;
    }
    if (activeIndex >= filtered.length) activeIndex = 0;
    filtered.forEach((cmd, idx) => {
      const selected = idx === activeIndex;
      const opt = el(
        'li',
        {
          id: cmd.id,
          role: 'option',
          className: 'cmd-option',
          'aria-selected': selected ? 'true' : 'false',
          onClick: () => {
            safeCloseDialog(dialog, cmd.id);
            cmd.run();
          },
        },
        el('span', {}, cmd.label),
        el('span', { className: 'domain-chip' }, cmd.shortcut)
      );
      listbox.appendChild(opt);
    });
    searchInput.setAttribute('aria-activedescendant', filtered[activeIndex].id);
  }

  searchInput.addEventListener('input', () => {
    const q = searchInput.value.trim().toLowerCase();
    filtered = q ? commands.filter((c) => c.label.toLowerCase().includes(q) || c.group.toLowerCase().includes(q)) : [...commands];
    activeIndex = 0;
    renderOptions();
  });

  searchInput.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      activeIndex = (activeIndex + 1) % Math.max(1, filtered.length);
      renderOptions();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      activeIndex = (activeIndex - 1 + Math.max(1, filtered.length)) % Math.max(1, filtered.length);
      renderOptions();
    } else if (e.key === 'Enter' && filtered[activeIndex]) {
      e.preventDefault();
      const chosen = filtered[activeIndex];
      safeCloseDialog(dialog, chosen.id);
      chosen.run();
    }
  });

  renderOptions();
  bodyEl.append(searchInput, listbox);
  footerEl.appendChild(el('span', { className: 'muted' }, 'Up/Down Select · Enter Run · Esc Close'));

  document.body.appendChild(dialog);
  safeShowModal(dialog);
  return dialog;
}

export function createShell(mountEl, { onRenderRoute }) {
  let mobileDrawerOpen = false;
  let lastKeyG = false;
  let keyGTimer = null;

  const shellEl = el('div', { className: 'app-shell' });
  const topbarEl = el('header', { className: 'topbar' });
  const deadmanEl = el('div', {
    id: 'deadman-banner',
    className: 'deadman-banner',
    role: 'alert',
    'aria-live': 'assertive',
    hidden: true,
  });
  const bodyEl = el('div', { className: 'shell-body' });
  const navEl = el('nav', { className: 'nav-rail scroller', 'aria-label': 'Primary' });
  const mainEl = el('main', { id: 'main-content', className: 'main-workspace' });
  const promptBarEl = el('footer', { className: 'prompt-bar', 'aria-label': 'Prompt-to-Change Bar' });

  bodyEl.append(navEl, mainEl);
  shellEl.append(topbarEl, deadmanEl, bodyEl, promptBarEl);
  mountEl.replaceChildren(shellEl);

  function navAnchor(href, label, extra = null) {
    const isActive = router.current.path === href || (href !== '/' && router.current.path.startsWith(href));
    return el(
      'a',
      {
        href,
        className: 'nav-link',
        'aria-current': isActive ? 'page' : null,
        onClick: (e) => {
          e.preventDefault();
          mobileDrawerOpen = false;
          navEl.classList.remove('drawer-open');
          router.navigate(href);
        },
      },
      el('span', {}, label),
      extra
    );
  }

  function renderDeadmanBanner() {
    const state = store.getState();
    const isUnreachable = store.isReadOnlyDegraded();
    if (!isUnreachable) {
      deadmanEl.hidden = true;
      deadmanEl.replaceChildren();
      return;
    }

    deadmanEl.hidden = false;
    deadmanEl.replaceChildren(
      el(
        'div',
        { className: 'deadman-banner-text' },
        el('span', { 'aria-hidden': 'true' }, '✕'),
        el('strong', {}, 'Control Plane Unreachable — Read-Only KV Snapshot Active'),
        el(
          'span',
          { className: 'tabular-nums' },
          `(adk-orchestrator heartbeat expired ${state.deadman.stale_seconds}s ago · last seen ${state.deadman.last_seen_iso}). Mutations paused.`
        )
      ),
      el(
        'div',
        { className: 'flex-row' },
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            onClick: () => store.refreshSnapshot(),
          },
          'Retry Check'
        )
      )
    );
  }

  function renderTopbar() {
    const state = store.getState();
    const cfg = getUiConfig();
    const activeRepos = state.repos.filter((r) => r.state === 'active').length;
    const hitlCount = state.approvals.length;

    const sseBadge =
      state.sseStatus === 'live'
        ? statusBadge('healthy', 'SSE Live')
        : state.sseStatus === 'reconnecting'
        ? statusBadge('drift', `Reconnecting (${state.sseRetrySeconds}s)`)
        : statusBadge('neutral', 'SSE Snapshot');

    topbarEl.replaceChildren(
      el(
        'div',
        { className: 'topbar-left' },
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm btn-ghost',
            'aria-label': 'Toggle navigation menu',
            'aria-expanded': mobileDrawerOpen ? 'true' : 'false',
            onClick: () => {
              mobileDrawerOpen = !mobileDrawerOpen;
              navEl.classList.toggle('drawer-open', mobileDrawerOpen);
            },
          },
          '☰'
        ),
        el(
          'a',
          {
            href: '/',
            className: 'brand-link',
            onClick: (e) => {
              e.preventDefault();
              router.navigate('/');
            },
          },
          el('span', { className: 'brand-mark', 'aria-hidden': 'true' }, 'AI'),
          el('span', {}, 'AIOps Console')
        ),
        el('span', { className: 'domain-chip', 'data-testid': 'topbar-domain' }, `Domain: ${cfg.base_domain} [${cfg.profile.toUpperCase()}]`),
        el(
          'div',
          { className: 'flex-row' },
          el(
            'button',
            { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/dev') },
            `DEV:${activeRepos}`
          ),
          el(
            'button',
            { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/stage') },
            `STAGE:${activeRepos}`
          ),
          el(
            'button',
            { type: 'button', className: hitlCount > 0 ? 'btn btn-sm btn-prod' : 'btn btn-sm', onClick: () => router.navigate('/prod') },
            hitlCount > 0 ? `PROD:${activeRepos} (${hitlCount} HITL)` : `PROD:${activeRepos}`
          )
        )
      ),
      el(
        'div',
        { className: 'topbar-right' },
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            'aria-label': 'Open Command Palette (Cmd+K)',
            onClick: () => openCommandPalette(),
          },
          'Search / Jump… (Cmd+K)'
        ),
        sseBadge,
        state.sseStatus === 'reconnecting'
          ? el('button', { type: 'button', className: 'btn btn-sm', onClick: () => store.reconnectNow() }, 'Reconnect Now')
          : null,
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            onClick: () => openAuthSessionDialog(),
          },
          `Op: ${state.auth.operatorId} [${state.auth.authenticated ? 'Session OK' : 'Sign In'}]`
        )
      )
    );
  }

  function renderNavRail() {
    const state = store.getState();
    const hitlBadge = state.approvals.length > 0 ? statusBadge('prod', String(state.approvals.length)) : null;
    const incBadge = state.open_incidents.length > 0 ? statusBadge('critical', String(state.open_incidents.length)) : null;

    const repoItems = state.repos.map((r) =>
      el(
        'li',
        { className: 'nav-repo-item' },
        el('div', { className: 'nav-repo-name' }, r.repo),
        el(
          'div',
          { className: 'nav-repo-actions' },
          el(
            'a',
            {
              href: `/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/pipeline`,
              onClick: (e) => {
                e.preventDefault();
                router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/pipeline`);
              },
            },
            'Board'
          ),
          el(
            'a',
            {
              href: `/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/logs`,
              onClick: (e) => {
                e.preventDefault();
                router.navigate(`/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/logs`);
              },
            },
            'Logs'
          )
        )
      )
    );

    navEl.replaceChildren(
      el(
        'div',
        {},
        el('p', { className: 'nav-group-title' }, 'Core'),
        el(
          'ul',
          { className: 'nav-list' },
          el('li', {}, navAnchor('/', 'Overview')),
          el('li', {}, navAnchor('/incidents', 'Incidents', incBadge)),
          el('li', {}, navAnchor('/reports', 'Reports')),
          el('li', {}, navAnchor('/evals', 'AI Evals'))
        )
      ),
      el(
        'div',
        {},
        el('p', { className: 'nav-group-title' }, 'Environments'),
        el(
          'ul',
          { className: 'nav-list' },
          el('li', {}, navAnchor('/dev', 'Dev')),
          el('li', {}, navAnchor('/stage', 'Stage')),
          el('li', {}, navAnchor('/prod', 'Prod', hitlBadge))
        )
      ),
      el(
        'div',
        {},
        el('p', { className: 'nav-group-title' }, 'Workbench'),
        el(
          'ul',
          { className: 'nav-list' },
          el('li', {}, navAnchor('/code', 'VS Code')),
          el('li', {}, navAnchor('/grafana', 'Grafana'))
        )
      ),
      el(
        'div',
        {},
        el('p', { className: 'nav-group-title' }, `Repos (${state.repos.length})`),
        el('ul', { className: 'nav-list' }, ...repoItems)
      )
    );
  }

  function renderPromptBar() {
    const state = store.getState();
    const readOnly = store.isReadOnlyDegraded();
    const route = router.current;
    const defaultScope = route.params?.owner && route.params?.repo ? `${route.params.owner}/${route.params.repo}` : 'all';

    const repoSelect = el(
      'select',
      { id: 'prompt-repo-scope', 'aria-label': 'Prompt repository scope' },
      el('option', { value: 'all', selected: defaultScope === 'all' }, 'All Managed Repos'),
      ...state.repos.map((r) => {
        const val = `${r.owner}/${r.repo}`;
        return el('option', { value: val, selected: defaultScope === val }, val);
      })
    );

    const defaultEnv = ['dev', 'stage', 'prod'].includes(route.name) ? route.name : 'dev';
    const envSelect = el(
      'select',
      { id: 'prompt-env-select', 'aria-label': 'Prompt target environment' },
      el('option', { value: 'dev', selected: defaultEnv === 'dev' }, 'dev (Qwen 4)'),
      el('option', { value: 'stage', selected: defaultEnv === 'stage' }, 'stage (Gemini)'),
      el('option', { value: 'prod', selected: defaultEnv === 'prod' }, 'prod (Gemini · HITL)')
    );

    const promptInput = el('input', {
      id: 'global-prompt-input',
      type: 'text',
      className: 'prompt-bar-input',
      'aria-label': 'Natural language AIOps prompt',
      placeholder: 'Fix 500 in python-ml-risk-svc, scaffold blank repo, or scale stage...',
    });

    const form = el(
      'form',
      {
        className: 'prompt-bar-form',
        onSubmit: (e) => {
          e.preventDefault();
          if (readOnly) return;
          const text = promptInput.value.trim();
          if (!text) return;
          const [owner, repo] = repoSelect.value === 'all' ? ['', ''] : repoSelect.value.split('/');
          openPromptExecutionDrawer({
            prompt: text,
            owner,
            repo,
            env: envSelect.value,
          });
          promptInput.value = '';
        },
      },
      el('span', { className: 'status-badge status-dev' }, 'AI Prompt'),
      repoSelect,
      envSelect,
      promptInput,
      el(
        'button',
        {
          type: 'submit',
          className: 'btn btn-primary btn-sm',
          'aria-disabled': readOnly ? 'true' : null,
          title: readOnly ? 'Unavailable while adk-orchestrator is unreachable' : null,
        },
        'Run Prompt'
      )
    );

    promptBarEl.replaceChildren(form);
  }

  function renderChrome() {
    renderTopbar();
    renderDeadmanBanner();
    renderNavRail();
    renderPromptBar();
  }

  // Global keyboard shortcuts (Cmd+K, /, g+<key>)
  function onKeyDown(e) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      openCommandPalette();
      return;
    }

    const tag = e.target?.tagName?.toLowerCase() || '';
    const inInput = ['input', 'textarea', 'select'].includes(tag) || e.target?.isContentEditable;
    if (inInput) return;

    if (e.key === '/') {
      e.preventDefault();
      document.getElementById('global-prompt-input')?.focus();
      return;
    }

    if (e.key.toLowerCase() === 'g' && !lastKeyG) {
      lastKeyG = true;
      clearTimeout(keyGTimer);
      keyGTimer = setTimeout(() => {
        lastKeyG = false;
      }, 900);
      return;
    }

    if (lastKeyG) {
      lastKeyG = false;
      clearTimeout(keyGTimer);
      const map = {
        h: '/',
        d: '/dev',
        s: '/stage',
        p: '/prod',
        i: '/incidents',
        r: '/reports',
        e: '/evals',
        c: '/code',
        g: '/grafana',
      };
      const dest = map[e.key.toLowerCase()];
      if (dest) {
        e.preventDefault();
        router.navigate(dest);
      }
    }
  }

  window.addEventListener('keydown', onKeyDown);

  const unsubStore = store.subscribe(() => {
    renderChrome();
    onRenderRoute(mainEl, router.current, { isUpdate: true });
  });

  const unsubRoute = router.subscribe((route) => {
    renderChrome();
    onRenderRoute(mainEl, route, { isUpdate: false });
  });

  renderChrome();

  return {
    mainEl,
    renderChrome,
    destroy() {
      window.removeEventListener('keydown', onKeyDown);
      clearTimeout(keyGTimer);
      unsubStore();
      unsubRoute();
    },
  };
}
