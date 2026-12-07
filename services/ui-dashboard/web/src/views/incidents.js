/**
 * Route `/incidents` — Causal Cascade Collapse, Dependency Subgraph (SVG + Table),
 * OTel Span Links (T1 -> T2 -> T3), Hybrid RAG Episodic Memory, and Human RCA Feedback.
 */

import { api } from '../lib/api.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el, safeSetHTML, svgEl } from '../lib/sanitize.js';
import { announcePolite } from '../lib/a11y.js';
import { mutationButton, responsiveTable, statusBadge } from '../components/ui.js';

let statusFilter = 'open';
let envFilter = 'all';
let chaosOnly = false;
let selectedId = null;
let subgraphMode = 'graph'; // 'graph' | 'table'
let cachedIncidents = null;

export function renderIncidents(container, { skipFetch = false } = {}) {
  const state = store.getState();
  const readOnly = store.isReadOnlyDegraded();

  if (!skipFetch) {
    api
      .getIncidents({ status: statusFilter, env: envFilter, chaos_only: chaosOnly })
      .then(({ data }) => {
        if (Array.isArray(data?.items)) {
          cachedIncidents = data.items;
          if (router.current.name === 'incidents') {
            renderIncidents(container, { skipFetch: true });
          }
        }
      })
      .catch(() => {});
  }

  const allItems = cachedIncidents ?? state.open_incidents ?? [];
  const filtered = allItems.filter((inc) => {
    if (statusFilter !== 'all' && inc.status && inc.status !== statusFilter) return false;
    if (envFilter !== 'all' && inc.env && inc.env !== envFilter) return false;
    if (chaosOnly && !inc.chaos_scenario) return false;
    return true;
  });

  if (!selectedId || !filtered.some((i) => i.id === selectedId)) {
    selectedId = filtered[0]?.id || null;
  }
  const activeInc = filtered.find((i) => i.id === selectedId) || null;

  const feedCards = filtered.map((inc) =>
    el(
      'button',
      {
        type: 'button',
        className: `card stack`,
        style: `text-align:start;width:100%;cursor:pointer;border-color:${inc.id === selectedId ? 'var(--accent-primary)' : 'var(--border-subtle)'};`,
        'aria-pressed': inc.id === selectedId ? 'true' : 'false',
        onClick: () => {
          selectedId = inc.id;
          renderIncidents(container, { skipFetch: true });
        },
      },
      el(
        'div',
        { className: 'flex-between' },
        el('strong', {}, inc.id),
        statusBadge(inc.severity === 'critical' ? 'critical' : inc.status === 'resolved' ? 'healthy' : 'drift', inc.severity || inc.status || 'open')
      ),
      el('div', {}, `Root Culprit: ${inc.root_service}`),
      el('div', { className: 'muted', style: 'font-size:12px;' }, `Collapsed ${(inc.collapsed_victims || []).length} downstream victim alert(s)`),
      el(
        'div',
        { className: 'flex-row' },
        statusBadge(inc.env || 'dev', inc.env || 'dev'),
        inc.chaos_scenario ? el('span', { className: 'domain-chip' }, `Chaos: ${inc.chaos_scenario}`) : null,
        inc.feedback ? statusBadge('healthy', `RCA Feedback: ${inc.feedback.verdict}`) : null
      )
    )
  );

  let detailPane;
  if (!activeInc) {
    detailPane = el(
      'div',
      { className: 'card stack' },
      statusBadge('healthy', 'All Systems Nominal — 0 Open Incidents'),
      el('p', { className: 'secondary' }, 'No incidents match the selected filters.'),
      el(
        'div',
        { className: 'flex-row' },
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/dev') }, 'Run Controlled Chaos in /dev'),
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/reports') }, 'View Past Postmortems')
      )
    );
  } else {
    const victims = activeInc.collapsed_victims || [];
    const spanLinks = activeInc.span_links || { deploy: 'T1-deploy', incident: 'T2-incident', rollback: 'T3-rollback' };

    const rcaHtmlBox = el('div', { className: 'card-subtle secondary' });
    safeSetHTML(
      rcaHtmlBox,
      activeInc.rca_summary_html ||
        `<p><strong>AI RCA Diagnosis:</strong> Root fault originated in <code>${activeInc.root_service}</code>, causing cascading errors across ${victims.length} upstream consumer(s).</p>`
    );

    let causalVisual;
    if (subgraphMode === 'table') {
      const edges =
        activeInc.causal_edges?.length > 0
          ? activeInc.causal_edges
          : victims.map((v) => ({ from: v, to: activeInc.root_service, role: 'Victim → Root Culprit' }));
      causalVisual = responsiveTable({
        id: 'causal-subgraph-table',
        caption: `Causal cascade dependency table for ${activeInc.id}`,
        columns: [
          { key: 'from', label: 'Upstream Service' },
          { key: 'to', label: 'Downstream Service' },
          { key: 'role', label: 'Causal Classification' },
        ],
        rows: edges,
      });
    } else {
      const svg = svgEl(
        'svg',
        {
          className: 'topology-svg',
          viewBox: '0 0 640 160',
          role: 'img',
          'aria-label': `Causal cascade graph showing culprit ${activeInc.root_service} and victims ${victims.join(', ')}`,
        },
        svgEl('title', {}, `Causal Cascade: ${activeInc.root_service} culprit`),
        ...victims.map((v, idx) => {
          const y = 20 + idx * 65;
          return svgEl(
            'g',
            {},
            svgEl('rect', { x: '20', y: String(y), width: '190', height: '48', rx: '6', fill: '#2e1908', stroke: '#f97316', 'stroke-width': '1.5' }),
            svgEl('text', { x: '32', y: String(y + 22), fill: '#fdba74', 'font-size': '11', 'font-weight': '700' }, `${v}`),
            svgEl('text', { x: '32', y: String(y + 38), fill: '#cbd5e1', 'font-size': '10' }, 'Collapsed Victim (Downstream 5xx)'),
            svgEl('line', { x1: '210', y1: String(y + 24), x2: '370', y2: '76', stroke: '#ef4444', 'stroke-width': '1.8' })
          );
        }),
        svgEl('rect', { x: '370', y: '44', width: '240', height: '64', rx: '8', fill: '#351015', stroke: '#ef4444', 'stroke-width': '2' }),
        svgEl('text', { x: '386', y: '72', fill: '#fca5a5', 'font-size': '12', 'font-weight': '700' }, `${activeInc.root_service}`),
        svgEl('text', { x: '386', y: '92', fill: '#f8fafc', 'font-size': '10' }, 'ROOT CULPRIT (Collapsed Cascade)')
      );
      causalVisual = svg;
    }

    // Human RCA Feedback Form
    let wrongMode = false;
    const actualSvcSelect = el(
      'select',
      { id: 'feedback-actual-root', 'aria-label': 'Actual Root Service' },
      ...[activeInc.root_service, ...victims, ...state.repos.map((r) => r.repo)]
        .filter((v, i, arr) => v && arr.indexOf(v) === i)
        .map((svc) => el('option', { value: svc }, svc))
    );
    const noteInput = el('textarea', {
      id: 'feedback-correction-note',
      rows: '3',
      placeholder: 'Explain the actual root cause so Episodic Memory and /evals improve...',
      required: true,
    });
    const wrongFormWrap = el('div', { className: 'stack', hidden: true });
    const feedbackStatus = el('div', { className: 'callout callout-info', role: 'status', hidden: true });

    async function submitFeedback(verdict, actualRoot, note) {
      if (readOnly) return;
      try {
        await api.submitIncidentFeedback(activeInc.id, {
          verdict,
          actual_root_service: actualRoot,
          correction_note: note,
        });
        activeInc.feedback = { verdict, actual_root_service: actualRoot, correction_note: note };
        feedbackStatus.textContent = `Saved Human RCA Feedback (${verdict}) — Episodic Memory updated & /evals recalculated.`;
        feedbackStatus.hidden = false;
        announcePolite(feedbackStatus.textContent);
      } catch (err) {
        feedbackStatus.className = 'callout callout-danger';
        feedbackStatus.textContent = err.message;
        feedbackStatus.hidden = false;
      }
    }

    wrongFormWrap.append(
      el(
        'form',
        {
          className: 'stack card-subtle',
          onSubmit: (e) => {
            e.preventDefault();
            submitFeedback('wrong', actualSvcSelect.value, noteInput.value.trim());
          },
        },
        el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'feedback-actual-root' }, 'Actual Root Service'), actualSvcSelect),
        el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'feedback-correction-note' }, 'Correction Note'), noteInput),
        el('button', { type: 'submit', className: 'btn btn-primary btn-sm', 'aria-disabled': readOnly ? 'true' : null }, 'Submit Correction Feedback')
      )
    );

    detailPane = el(
      'section',
      { className: 'card stack', 'aria-label': `Incident ${activeInc.id} Detail` },
      el(
        'div',
        { className: 'flex-between' },
        el('h2', { className: 'section-heading', style: 'margin:0;' }, `${activeInc.id} — Root Culprit: ${activeInc.root_service}`),
        el('div', { className: 'flex-row' }, statusBadge('critical', activeInc.severity || 'critical'), statusBadge(activeInc.env || 'dev', activeInc.env || 'dev'))
      ),
      el(
        'div',
        { className: 'callout callout-info' },
        el('strong', {}, `Causal Cascade Collapse: ${victims.length + 1} alerts → 1 Root Incident`),
        victims.length > 0 ? el('div', { className: 'secondary' }, `Collapsed Victims: ${victims.join(', ')}`) : null
      ),
      el(
        'div',
        { className: 'flex-between' },
        el('h3', { className: 'sub-heading', style: 'margin:0;' }, 'Causal Dependency Subgraph'),
        el(
          'div',
          { className: 'flex-row' },
          el('button', { type: 'button', className: `btn btn-sm ${subgraphMode === 'graph' ? 'btn-primary' : ''}`, onClick: () => { subgraphMode = 'graph'; renderIncidents(container, { skipFetch: true }); } }, 'Graph'),
          el('button', { type: 'button', className: `btn btn-sm ${subgraphMode === 'table' ? 'btn-primary' : ''}`, onClick: () => { subgraphMode = 'table'; renderIncidents(container, { skipFetch: true }); } }, 'Semantic Table')
        )
      ),
      causalVisual,
      el(
        'div',
        { className: 'flex-row' },
        el('strong', {}, 'OTel Span Links:'),
        el('span', { className: 'domain-chip mono' }, `T1 Deploy: ${spanLinks.deploy || '—'}`),
        '→',
        el('span', { className: 'domain-chip mono' }, `T2 Incident: ${spanLinks.incident || '—'}`),
        '→',
        el('span', { className: 'domain-chip mono' }, `T3 Rollback: ${spanLinks.rollback || 'pending'}`)
      ),
      rcaHtmlBox,
      (activeInc.rag_matches || []).length > 0
        ? el(
            'div',
            { className: 'card-subtle stack' },
            el('strong', {}, 'Episodic Memory Matches (Hybrid RAG)'),
            el('ul', { style: 'margin:0;padding-left:18px;' }, ...activeInc.rag_matches.map((m) => el('li', {}, `${m.id || m.title} (score: ${m.score ?? '0.9'})`)))
          )
        : null,
      el(
        'div',
        { className: 'flex-row' },
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate(`/repos/${encodeURIComponent(activeInc.owner || 'admin')}/${encodeURIComponent(activeInc.root_service)}/logs?env=${activeInc.env || 'dev'}`) }, 'Inspect Isolated Logs'),
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/reports') }, 'View Postmortem →')
      ),
      el(
        'div',
        { className: 'card-subtle stack' },
        el('h3', { className: 'sub-heading', style: 'margin:0;' }, 'Human RCA Feedback (Updates Episodic Memory & /evals)'),
        feedbackStatus,
        el(
          'div',
          { className: 'flex-row' },
          mutationButton('👍 Accurate RCA', {
            className: 'btn btn-success btn-sm',
            readOnly,
            onClick: () => submitFeedback('accurate', activeInc.root_service, 'Confirmed accurate by operator'),
          }),
          mutationButton('👎 Wrong RCA — Add Correction', {
            className: 'btn btn-danger btn-sm',
            readOnly,
            onClick: () => {
              wrongMode = !wrongMode;
              wrongFormWrap.hidden = !wrongMode;
            },
          })
        ),
        wrongFormWrap
      )
    );
  }

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, 'Incidents & Causal RCA'),
      el(
        'div',
        { className: 'flex-row' },
        ...['open', 'resolved', 'all'].map((st) =>
          el(
            'button',
            {
              type: 'button',
              className: `btn btn-sm ${statusFilter === st ? 'btn-primary' : ''}`,
              'aria-pressed': statusFilter === st ? 'true' : 'false',
              onClick: () => {
                statusFilter = st;
                renderIncidents(container, { skipFetch: false });
              },
            },
            st.charAt(0).toUpperCase() + st.slice(1)
          )
        ),
        el(
          'select',
          {
            'aria-label': 'Filter incidents by environment',
            onChange: (e) => {
              envFilter = e.target.value;
              renderIncidents(container, { skipFetch: false });
            },
          },
          ...['all', 'dev', 'stage', 'prod'].map((eName) => el('option', { value: eName, selected: envFilter === eName }, `Env: ${eName}`))
        ),
        el(
          'label',
          { className: 'flex-row' },
          el('input', {
            type: 'checkbox',
            checked: chaosOnly,
            onChange: (e) => {
              chaosOnly = e.target.checked;
              renderIncidents(container, { skipFetch: false });
            },
          }),
          'Chaos Only'
        )
      )
    ),
    el(
      'div',
      { className: 'incidents-split' },
      el('section', { className: 'stack', 'aria-label': 'Incident Feed' }, ...(feedCards.length > 0 ? feedCards : [el('div', { className: 'callout' }, 'No incidents in feed.')])),
      detailPane
    )
  );
}
