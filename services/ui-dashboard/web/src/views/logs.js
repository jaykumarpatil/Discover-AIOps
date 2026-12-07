/**
 * Route `/repos/:owner/:repo/logs` — Per-Repo Isolated Log Console & Side-by-Side RCA Workbench.
 * - Hydrates via bounded 200-line tail -> filtered SSE `log.line` (ring buffer <= 2000 lines, NEVER inside live region!).
 * - `Jump to Crash (Previous: true)` calls GET /api/v1/repos/{o}/{r}/logs/tail?previous=true&limit=200.
 * - Highlights DLP tokens matching /\[REDACTED:(SECRET|PII)(?::[A-Z_]+)?\]/g as non-alarm chips.
 * - Workbench Tabs: ADK RCA Insights | On-Demand Polyglot Profiler (pprof / v8_heap / actuator_threaddump / tracemalloc) | PR Diff.
 */

import { api } from '../lib/api.js';
import { getGrafanaLokiUrl } from '../lib/config.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el, renderDlpText } from '../lib/sanitize.js';
import { announcePolite } from '../lib/a11y.js';
import { codeDiffViewer, mutationButton, responsiveTable, statusBadge } from '../components/ui.js';
import { openPromptExecutionDrawer } from '../components/shell.js';

const MAX_RING_LINES = 2000;

let activeUnsubLog = null;
let activeKeyHandler = null;

export function cleanupLogsView() {
  if (activeUnsubLog) {
    activeUnsubLog();
    activeUnsubLog = null;
  }
  if (activeKeyHandler) {
    window.removeEventListener('keydown', activeKeyHandler);
    activeKeyHandler = null;
  }
}

export function renderLogs(container, params, query) {
  cleanupLogsView();

  const { owner, repo } = params;
  const readOnly = store.isReadOnlyDegraded();
  let env = query?.get('env') || 'dev';
  const selectedPod = 'all';
  const selectedContainer = 'app';
  let levelFilter = 'ALL';
  let regexFilter = '';
  let paused = false;
  let bufferedCount = 0;
  let showingPreviousCrash = false;
  let activeWorkbenchTab = 'rca'; // 'rca' | 'profiler' | 'diff'
  let lines = [];
  let profilerSnapshot = null;
  let profilerLoading = false;
  let profilerError = '';

  const streamEl = el('div', {
    className: 'log-stream-container scroller',
    role: 'region',
    'aria-label': `Isolated log stream for ${owner}/${repo}`,
    tabindex: '0',
  });
  const pauseBtn = el('button', { type: 'button', className: 'btn btn-sm' }, 'Pause Auto-Scroll');
  const bufferedPill = el('button', { type: 'button', className: 'btn btn-primary btn-sm', hidden: true });
  const crashDivider = el(
    'div',
    { className: 'crash-divider', 'data-testid': 'crash-tail-divider', hidden: true },
    'Showing Terminated Container Tail (Previous: true) — Auto-scroll paused to pin crash trace'
  );
  const workbenchPanel = el('div', { className: 'stack' });
  const lokiLink = el('a', {
    href: getGrafanaLokiUrl({ env, owner, repo }),
    target: '_blank',
    rel: 'noopener noreferrer',
    className: 'btn btn-sm',
  }, '↗ Open in Grafana Loki');

  function updateLokiLink() {
    lokiLink.href = getGrafanaLokiUrl({ env, owner, repo, pod: selectedPod, regex: regexFilter });
  }

  function renderLogLines() {
    let re = null;
    if (regexFilter.trim()) {
      try {
        re = new RegExp(regexFilter.trim(), 'i');
      } catch {
        re = null;
      }
    }

    const filtered = lines.filter((l) => {
      if (levelFilter !== 'ALL' && String(l.level || 'INFO').toUpperCase() !== levelFilter) return false;
      if (selectedPod !== 'all' && l.pod && l.pod !== selectedPod) return false;
      if (re && !re.test(`${l.message || ''} ${l.trace_id || ''}`)) return false;
      return true;
    });

    streamEl.replaceChildren();
    if (showingPreviousCrash) {
      crashDivider.hidden = false;
      streamEl.appendChild(crashDivider);
    } else {
      crashDivider.hidden = true;
    }

    if (filtered.length === 0) {
      streamEl.appendChild(el('div', { className: 'muted', style: 'padding:12px;' }, 'No log lines match the active filter.'));
      return;
    }

    const frag = document.createDocumentFragment();
    for (const line of filtered) {
      const lvl = String(line.level || 'INFO').toUpperCase();
      const msgSpan = el('span', {});
      msgSpan.appendChild(renderDlpText(line.message || ''));
      if (line.trace_id) {
        msgSpan.appendChild(document.createTextNode(' '));
        msgSpan.appendChild(el('span', { className: 'domain-chip tabular-nums' }, `trace=${String(line.trace_id).slice(0, 12)}`));
      }

      frag.appendChild(
        el(
          'div',
          { className: 'log-line', 'data-log-level': lvl },
          el('span', { className: 'log-ts tabular-nums' }, line.ts ? String(line.ts).slice(11, 23) : '—'),
          el('span', { className: `log-level log-level-${lvl}` }, `[${lvl.padEnd(5, ' ')}]`),
          msgSpan
        )
      );
    }
    streamEl.appendChild(frag);

    if (!paused) {
      streamEl.scrollTop = streamEl.scrollHeight;
    }
  }

  function updatePauseUI() {
    pauseBtn.textContent = paused ? `Resume Auto-Scroll${bufferedCount > 0 ? ` (+${bufferedCount})` : ''}` : 'Pause Auto-Scroll';
    bufferedPill.hidden = !(paused && bufferedCount > 0);
    bufferedPill.textContent = `Jump to Latest (+${bufferedCount} buffered)`;
  }

  async function hydrateTail({ previous = false } = {}) {
    showingPreviousCrash = previous;
    if (previous) {
      paused = true;
      updatePauseUI();
    }
    try {
      const { data } = await api.getLogTail(owner, repo, {
        env,
        pod: selectedPod,
        container: selectedContainer,
        limit: 200,
        previous,
        level: levelFilter,
        regex: regexFilter,
      });
      lines = Array.isArray(data?.lines) ? data.lines.slice(-MAX_RING_LINES) : [];
      if (previous) {
        announcePolite(`Loaded ${lines.length} terminated container crash log lines (previous=true).`);
      }
      renderLogLines();
    } catch {
      renderLogLines();
    }
  }

  function renderWorkbench() {
    workbenchPanel.replaceChildren();
    const state = store.getState();

    if (activeWorkbenchTab === 'rca') {
      const inc = state.open_incidents.find((i) => i.root_service === repo || (i.collapsed_victims || []).includes(repo));
      const askInput = el('input', {
        id: 'ask-adk-logs-input',
        type: 'text',
        placeholder: 'Why did this pod crash or spike 5xx?',
        style: 'flex:1;',
      });

      workbenchPanel.append(
        inc
          ? el(
              'div',
              { className: 'card-subtle stack' },
              el('div', { className: 'flex-between' }, el('strong', {}, `Active Root Incident: ${inc.id}`), statusBadge('critical', inc.severity || 'critical')),
              el('div', {}, `Root Culprit: ${inc.root_service}`),
              inc.collapsed_victims?.length
                ? el('div', { className: 'secondary' }, `Collapsed Victims: ${inc.collapsed_victims.join(', ')}`)
                : null,
              el(
                'button',
                { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/incidents') },
                'Open Causal RCA Graph →'
              )
            )
          : el('div', { className: 'callout' }, `No active critical root incident for ${repo} in ${env}.`),
        el(
          'form',
          {
            className: 'flex-row',
            onSubmit: (e) => {
              e.preventDefault();
              if (readOnly || !askInput.value.trim()) return;
              openPromptExecutionDrawer({ prompt: askInput.value.trim(), owner, repo, env });
              askInput.value = '';
            },
          },
          el('label', { className: 'visually-hidden', for: 'ask-adk-logs-input' }, 'Ask ADK about these logs'),
          askInput,
          mutationButton('Ask ADK', { className: 'btn btn-primary btn-sm', readOnly, type: 'submit' })
        )
      );
    } else if (activeWorkbenchTab === 'profiler') {
      const sourceLabels = {
        pprof: 'Go /debug/pprof',
        v8_heap: 'Node.js V8 /debug/heap',
        actuator_threaddump: 'Java Spring Actuator /threaddump',
        tracemalloc: 'Python tracemalloc /debug/memory',
      };

      const captureBtn = el(
        'button',
        {
          type: 'button',
          className: 'btn btn-primary btn-sm',
          disabled: profilerLoading,
          onClick: async () => {
            profilerLoading = true;
            profilerError = '';
            renderWorkbench();
            try {
              const { data } = await api.captureProfilerSnapshot(owner, repo, env, {
                pod: selectedPod === 'all' ? `${repo}-0` : selectedPod,
                duration_sec: 5,
              });
              profilerSnapshot = data;
              announcePolite(`Captured ${data?.source || 'runtime'} profiler snapshot for ${repo}.`);
            } catch (err) {
              profilerError = err.message || 'Profiler capture failed.';
            } finally {
              profilerLoading = false;
              renderWorkbench();
            }
          },
        },
        profilerLoading ? 'Capturing 5s Snapshot...' : 'Capture 5s Polyglot Profiler Snapshot'
      );

      workbenchPanel.append(
        el('div', { className: 'flex-between' }, el('strong', {}, 'On-Demand Polyglot Runtime Profiler'), captureBtn),
        el('div', { className: 'muted', style: 'font-size:12px;' }, 'Supports: pprof (Go) · v8_heap (Node) · actuator_threaddump (Java) · tracemalloc (Python)'),
        profilerError ? el('div', { className: 'callout callout-danger', role: 'alert' }, profilerError) : null
      );

      if (profilerSnapshot) {
        const heapMb = profilerSnapshot.heap_used_bytes
          ? `${(profilerSnapshot.heap_used_bytes / (1024 * 1024)).toFixed(1)} MiB`
          : '—';
        workbenchPanel.append(
          el(
            'div',
            { className: 'card-subtle flex-row' },
            statusBadge('canary', sourceLabels[profilerSnapshot.source] || profilerSnapshot.source || 'profiler'),
            el('span', { className: 'domain-chip' }, `Lang: ${profilerSnapshot.language || 'unknown'}`),
            el('span', { className: 'domain-chip tabular-nums' }, `Heap: ${heapMb}`)
          ),
          responsiveTable({
            id: 'profiler-hotspots-table',
            caption: `Top hotspots from ${profilerSnapshot.source} on ${profilerSnapshot.pod}`,
            columns: [
              { key: 'symbol', label: 'Symbol / Location', render: (r) => el('code', {}, r.symbol) },
              { key: 'metric', label: 'Metric', numeric: true },
              { key: 'pct', label: 'Share %', numeric: true, render: (r) => `${Number(r.pct || 0).toFixed(1)}%` },
            ],
            rows: profilerSnapshot.top_hotspots || [],
          }),
          profilerSnapshot.raw_summary
            ? el('pre', { className: 'card-subtle mono', style: 'margin:0;white-space:pre-wrap;font-size:12px;' }, renderDlpText(profilerSnapshot.raw_summary))
            : null
        );
      }
    } else {
      workbenchPanel.append(
        codeDiffViewer({
          label: `Latest commit / Fix PR diff for ${owner}/${repo}`,
          files: [
            {
              path: `${repo}/handler`,
              original: 'if len(items) == 0 {\n  return total / len(items)\n}',
              modified: 'if len(items) == 0 {\n  return 0, ErrEmptyInput\n}',
            },
          ],
        }),
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            onClick: () => router.navigate(`/code?repo=${encodeURIComponent(`${owner}/${repo}`)}`),
          },
          'Edit Branch in VS Code (/code)'
        )
      );
    }
  }

  pauseBtn.addEventListener('click', () => {
    paused = !paused;
    if (!paused) {
      bufferedCount = 0;
      streamEl.scrollTop = streamEl.scrollHeight;
    }
    updatePauseUI();
  });

  bufferedPill.addEventListener('click', () => {
    paused = false;
    bufferedCount = 0;
    showingPreviousCrash = false;
    updatePauseUI();
    renderLogLines();
  });

  streamEl.addEventListener('scroll', () => {
    const nearBottom = streamEl.scrollHeight - streamEl.scrollTop - streamEl.clientHeight < 24;
    if (!nearBottom && !paused) {
      paused = true;
      updatePauseUI();
    }
  });

  activeUnsubLog = store.onEvent('log.line', (line) => {
    if (line.owner && line.owner !== owner) return;
    if (line.repo && line.repo !== repo) return;
    if (line.env && line.env !== env) return;
    lines.push(line);
    if (lines.length > MAX_RING_LINES) {
      lines = lines.slice(-MAX_RING_LINES);
    }
    if (paused) {
      bufferedCount += 1;
      updatePauseUI();
    } else {
      renderLogLines();
    }
  });

  activeKeyHandler = (e) => {
    const tag = e.target?.tagName?.toLowerCase() || '';
    if (['input', 'textarea', 'select'].includes(tag)) return;
    if (e.key.toLowerCase() === 'p') {
      e.preventDefault();
      pauseBtn.click();
    }
  };
  window.addEventListener('keydown', activeKeyHandler);

  const regexInput = el('input', {
    id: 'logs-regex-input',
    type: 'search',
    'aria-label': 'Filter logs by regex',
    placeholder: 'Regex filter (e.g. ZeroDivision|timeout|500)',
    onInput: (e) => {
      regexFilter = e.target.value;
      updateLokiLink();
      renderLogLines();
    },
  });

  const toolbar = el(
    'div',
    { className: 'card stack' },
    el(
      'div',
      { className: 'flex-row' },
      el('label', { className: 'field-label', for: 'logs-env-select', style: 'margin:0;' }, 'Env'),
      el(
        'select',
        {
          id: 'logs-env-select',
          onChange: (e) => {
            env = e.target.value;
            updateLokiLink();
            hydrateTail({ previous: false });
          },
        },
        ...['dev', 'stage', 'prod'].map((eName) => el('option', { value: eName, selected: env === eName }, eName))
      ),
      ...['ALL', 'INFO', 'WARN', 'ERROR', 'FATAL'].map((lvl) =>
        el(
          'button',
          {
            type: 'button',
            className: `btn btn-sm ${levelFilter === lvl ? 'btn-primary' : ''}`,
            'aria-pressed': levelFilter === lvl ? 'true' : 'false',
            onClick: (e) => {
              levelFilter = lvl;
              toolbar.querySelectorAll('[data-level-btn]').forEach((b) => {
                const active = b.getAttribute('data-level-btn') === lvl;
                b.classList.toggle('btn-primary', active);
                b.setAttribute('aria-pressed', active ? 'true' : 'false');
              });
              renderLogLines();
              e.currentTarget.focus();
            },
            'data-level-btn': lvl,
          },
          lvl
        )
      ),
      regexInput
    ),
    el(
      'div',
      { className: 'flex-row' },
      pauseBtn,
      bufferedPill,
      el(
        'button',
        {
          type: 'button',
          className: 'btn btn-danger btn-sm',
          'data-testid': 'jump-to-crash-btn',
          onClick: () => hydrateTail({ previous: true }),
        },
        '⚡ Jump to Crash (Previous: true)'
      ),
      lokiLink
    )
  );

  const workbenchTabs = el(
    'div',
    { className: 'tablist', role: 'tablist', 'aria-label': 'Log Triage Workbench Tabs' },
    ...[
      { id: 'rca', label: 'ADK RCA Insights' },
      { id: 'profiler', label: 'Polyglot Profiler' },
      { id: 'diff', label: 'PR Diff' },
    ].map((t) =>
      el(
        'button',
        {
          type: 'button',
          role: 'tab',
          className: 'tab-btn',
          'aria-selected': activeWorkbenchTab === t.id ? 'true' : 'false',
          onClick: () => {
            activeWorkbenchTab = t.id;
            workbenchTabs.querySelectorAll('[role="tab"]').forEach((btn, idx) => {
              const match = ['rca', 'profiler', 'diff'][idx] === activeWorkbenchTab;
              btn.setAttribute('aria-selected', match ? 'true' : 'false');
            });
            renderWorkbench();
          },
        },
        t.label
      )
    )
  );

  renderWorkbench();
  updateLokiLink();

  container.replaceChildren(
    el(
      'nav',
      { className: 'breadcrumb', 'aria-label': 'Breadcrumb' },
      el('a', { href: '/', onClick: (e) => { e.preventDefault(); router.navigate('/'); } }, 'Overview'),
      ' / ',
      el('span', {}, `${owner}/${repo}`),
      ' / Logs'
    ),
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, `${owner}/${repo} — Isolated Log Console`),
      el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/pipeline`) }, 'Pipeline Board')
    ),
    toolbar,
    el(
      'div',
      { className: 'logs-split' },
      el('section', { className: 'stack' }, el('h2', { className: 'sub-heading', style: 'margin:0;' }, 'Live Isolated Log Stream (KV → 200-line tail → SSE)'), streamEl),
      el('aside', { className: 'card stack', 'aria-label': 'Context Workbench' }, workbenchTabs, workbenchPanel)
    )
  );

  hydrateTail({ previous: false });
}
