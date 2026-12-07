/**
 * Route `/evals` — AI Evaluation Scoreboard (LM Studio Qwen 4 vs Google Gemini)
 * + Daily Gemini USD Spend Cap Circuit Breaker + Chaos Replay Runs.
 */

import { api } from '../lib/api.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el } from '../lib/sanitize.js';
import { announceAssertive, announcePolite } from '../lib/a11y.js';
import { mutationButton, responsiveTable, statusBadge } from '../components/ui.js';

const evalRange = '30d';
let cachedEvals = null;

export function renderEvals(container, { skipFetch = false } = {}) {
  const readOnly = store.isReadOnlyDegraded();

  if (!skipFetch) {
    api
      .getEvals(evalRange)
      .then(({ data }) => {
        if (data) {
          cachedEvals = data;
          if (router.current.name === 'evals') {
            renderEvals(container, { skipFetch: true });
          }
        }
      })
      .catch(() => {});
  }

  const data = cachedEvals || {
    gemini_spend: { today_usd: 0, daily_cap_usd: 10, halted: false },
    providers: {
      lm_studio_qwen4: {
        rca_accuracy_pct: 0,
        correct: 0,
        total: 0,
        false_positive_pct: 0,
        median_mttd: '—',
        median_mttr: '—',
        avg_tool_calls: 0,
        avg_turns: 0,
        total_tokens: '0',
        est_cost_usd: 0,
      },
      gemini: {
        rca_accuracy_pct: 0,
        correct: 0,
        total: 0,
        false_positive_pct: 0,
        median_mttd: '—',
        median_mttr: '—',
        avg_tool_calls: 0,
        avg_turns: 0,
        total_tokens: '0',
        est_cost_usd: 0,
      },
    },
    runs: [],
  };

  const spend = data.gemini_spend || { today_usd: 0, daily_cap_usd: 10, halted: false };
  const pct = spend.daily_cap_usd > 0 ? Math.min(100, Math.round((spend.today_usd / spend.daily_cap_usd) * 100)) : 0;
  const halted = Boolean(spend.halted || pct >= 100);
  const fillClass = halted ? 'fill-critical' : pct >= 80 ? 'fill-warn' : 'fill-healthy';

  const qwen = data.providers?.lm_studio_qwen4 || {};
  const gemini = data.providers?.gemini || {};

  function providerCard(title, subtitle, p, badgeKind) {
    return el(
      'article',
      { className: 'card stack' },
      el('div', { className: 'flex-between' }, el('h2', { className: 'sub-heading', style: 'margin:0;' }, title), statusBadge(badgeKind, subtitle)),
      el(
        'div',
        { className: 'grid-2 tabular-nums' },
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'RCA Accuracy'), el('div', { className: 'kpi-value' }, `${p.rca_accuracy_pct ?? 0}%`)),
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'False-Positive Rate'), el('div', { className: 'kpi-value' }, `${p.false_positive_pct ?? 0}%`)),
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'Median MTTD / MTTR'), el('div', { className: 'kpi-value', style: 'font-size:1.1rem;' }, `${p.median_mttd || '—'} / ${p.median_mttr || '—'}`)),
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'Tokens / Est. Spend'), el('div', { className: 'kpi-value', style: 'font-size:1.1rem;' }, `${p.total_tokens || '0'} / $${Number(p.est_cost_usd || 0).toFixed(2)}`))
      ),
      el('div', { className: 'muted tabular-nums', style: 'font-size:12px;' }, `Avg Tool Calls: ${p.avg_tool_calls ?? 0} · Avg Turns: ${p.avg_turns ?? 0} · Matches: ${p.correct ?? 0}/${p.total ?? 0}`)
    );
  }

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, 'AI Evaluation Scoreboard & LLM Cost Governance'),
      el(
        'div',
        { className: 'flex-row' },
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => router.navigate('/reports') }, 'Export AI Eval Report'),
        mutationButton('Run Eval Replay', {
          className: 'btn btn-primary btn-sm',
          readOnly,
          onClick: async () => {
            try {
              await api.runEval({ range: evalRange });
              announcePolite('Triggered AI evaluation replay.');
              renderEvals(container, { skipFetch: false });
            } catch (err) {
              announceAssertive(err.message);
            }
          },
        })
      )
    ),
    el(
      'section',
      { className: `card stack ${halted ? 'callout-danger' : pct >= 80 ? 'callout-warn' : ''}`, 'aria-label': 'Daily Gemini Budget Cap' },
      el(
        'div',
        { className: 'flex-between tabular-nums' },
        el('strong', {}, `Daily Gemini Spend Cap: $${Number(spend.today_usd || 0).toFixed(2)} / $${Number(spend.daily_cap_usd || 10).toFixed(2)} (${pct}%)`),
        halted
          ? statusBadge('critical', 'Gemini Cap Reached — Escalating New Incidents to Humans')
          : pct >= 80
          ? statusBadge('drift', 'Approaching Budget Cap (>= 80%)')
          : statusBadge('healthy', 'Budget Cap OK')
      ),
      el(
        'div',
        { className: 'progress-track', role: 'progressbar', 'aria-label': 'Daily Gemini USD spend percentage', 'aria-valuenow': String(pct), 'aria-valuemin': '0', 'aria-valuemax': '100' },
        el('div', { className: `progress-fill ${fillClass}`, style: `width:${pct}%;` })
      ),
      el('div', { className: 'muted', style: 'font-size:12px;' }, 'Guardrails: max_tool_calls=8 · max_llm_turns=6 · DLP Prompt Redactor: Active')
    ),
    el(
      'section',
      { className: 'grid-2', 'aria-label': 'Side-by-Side Provider Comparison' },
      providerCard('Local LM Studio · Qwen 4', 'dev environment', qwen, 'dev'),
      providerCard('Google Gemini', 'stage & prod environments', gemini, 'prod')
    ),
    responsiveTable({
      id: 'eval-runs-table',
      caption: 'Evaluation & Chaos Replay Runs',
      columns: [
        { key: 'id', label: 'Run ID' },
        { key: 'scenario', label: 'Scenario' },
        { key: 'provider', label: 'Provider / Model' },
        { key: 'ground_truth', label: 'Ground Truth' },
        { key: 'predicted', label: 'Predicted' },
        {
          key: 'match',
          label: 'Result',
          render: (r) => (r.match ? statusBadge('healthy', 'Match') : statusBadge('critical', 'Override')),
        },
        { key: 'cost_usd', label: 'Cost', numeric: true, render: (r) => `$${Number(r.cost_usd || 0).toFixed(2)}` },
      ],
      rows: data.runs || [],
    })
  );
}
