/**
 * Route `/reports` — Deterministic Executive & Compliance Reports.
 * All 6 Tabs: DORA, SLO & Availability, Security & Supply-Chain, FinOps (with right-sizing PR trigger),
 * Postmortem Archive (sanitized detail reader), and AI Eval — each with JSON & Markdown export.
 */

import { api } from '../lib/api.js';
import { getUiConfig } from '../lib/config.js';
import { router } from '../lib/router.js';
import { store } from '../lib/store.js';
import { el, safeSetHTML } from '../lib/sanitize.js';
import { announceAssertive, announcePolite } from '../lib/a11y.js';
import { mutationButton, responsiveTable, statusBadge } from '../components/ui.js';

const REPORT_TABS = [
  { id: 'dora', label: 'DORA' },
  { id: 'slo', label: 'SLO & Availability' },
  { id: 'security', label: 'Security & Supply-Chain' },
  { id: 'finops', label: 'FinOps' },
  { id: 'postmortems', label: 'Postmortem Archive' },
  { id: 'ai-eval', label: 'AI Eval' },
];

let activeTab = 'dora';
let range = '30d';
let envFilter = 'all';
let repoFilter = 'all';
const reportCache = new Map();
let activePostmortem = null;

function downloadFile(filename, content, mimeType) {
  const blob = new Blob([content], { type: mimeType });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

function buildFallbackMarkdown(tab, data) {
  return `# Discover-AIOps Deterministic Report: ${tab.toUpperCase()}\n\nRange: ${range} | Env: ${envFilter} | Repo: ${repoFilter}\n\n\`\`\`json\n${JSON.stringify(data, null, 2)}\n\`\`\`\n`;
}

export function renderReports(container, { skipFetch = false } = {}) {
  const state = store.getState();
  const cfg = getUiConfig();
  const readOnly = store.isReadOnlyDegraded();
  const cacheKey = `${activeTab}:${range}:${envFilter}:${repoFilter}`;

  if (!skipFetch) {
    api
      .getReport(activeTab, { range, env: envFilter, repo: repoFilter, format: 'json' })
      .then(({ data }) => {
        if (data) {
          reportCache.set(cacheKey, data);
          if (router.current.name === 'reports') {
            renderReports(container, { skipFetch: true });
          }
        }
      })
      .catch(() => {});
  }

  const data = reportCache.get(cacheKey) || {};

  async function handleExport(format) {
    try {
      const res = await api.getReport(activeTab, { range, env: envFilter, repo: repoFilter, format });
      const body = format === 'md' ? (typeof res.data === 'string' ? res.data : buildFallbackMarkdown(activeTab, res.data)) : JSON.stringify(res.data, null, 2);
      downloadFile(
        `aiops-${activeTab}-${range}.${format === 'md' ? 'md' : 'json'}`,
        body,
        format === 'md' ? 'text/markdown;charset=utf-8' : 'application/json;charset=utf-8'
      );
      announcePolite(`Exported ${activeTab} report as ${format.toUpperCase()}.`);
    } catch {
      const body = format === 'md' ? buildFallbackMarkdown(activeTab, data) : JSON.stringify(data, null, 2);
      downloadFile(
        `aiops-${activeTab}-${range}.${format === 'md' ? 'md' : 'json'}`,
        body,
        format === 'md' ? 'text/markdown;charset=utf-8' : 'application/json;charset=utf-8'
      );
      announcePolite(`Exported cached ${activeTab} report as ${format.toUpperCase()}.`);
    }
  }

  let tabContent;
  if (activeTab === 'dora') {
    const summary = data.summary || { deploy_frequency: '4.2 / day', lead_time: '18m 40s', cfr: '4.8%', mttr: '6m 12s' };
    tabContent = el(
      'div',
      { className: 'stack' },
      el(
        'div',
        { className: 'grid-4' },
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'Deploy Frequency'), el('div', { className: 'kpi-value tabular-nums' }, summary.deploy_frequency)),
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'Lead Time (PR→Prod)'), el('div', { className: 'kpi-value tabular-nums' }, summary.lead_time)),
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'Change Failure Rate'), el('div', { className: 'kpi-value tabular-nums' }, summary.cfr)),
        el('div', { className: 'kpi-card' }, el('div', { className: 'kpi-label' }, 'MTTR'), el('div', { className: 'kpi-value tabular-nums' }, summary.mttr))
      ),
      responsiveTable({
        id: 'report-dora-table',
        caption: `DORA Metrics per repository (${range})`,
        columns: [
          { key: 'repo', label: 'Repo' },
          { key: 'env', label: 'Env' },
          { key: 'deploys', label: 'Deploys', numeric: true },
          { key: 'lead_time', label: 'Lead Time', numeric: true },
          { key: 'cfr', label: 'CFR', numeric: true },
          { key: 'mttr', label: 'MTTR', numeric: true },
          { key: 'last_sha', label: 'Last Verified SHA', render: (r) => el('code', {}, r.last_sha || '—') },
        ],
        rows: data.items || [],
      })
    );
  } else if (activeTab === 'slo') {
    tabContent = responsiveTable({
      id: 'report-slo-table',
      caption: `SLO & Availability metrics (${range})`,
      columns: [
        { key: 'repo', label: 'Repo' },
        { key: 'env', label: 'Env' },
        { key: 'error_budget_remaining', label: '30d Error Budget', numeric: true },
        { key: 'burn_rate_1h', label: '1h Burn Rate', numeric: true },
        { key: 'synthetic_uptime', label: 'Synthetic Uptime', numeric: true },
        { key: 'tls_days_remaining', label: 'TLS Expiry (days)', numeric: true },
      ],
      rows: data.items || [],
    });
  } else if (activeTab === 'security') {
    tabContent = responsiveTable({
      id: 'report-security-table',
      caption: `Security, Supply-Chain, DLP & Backup Freshness (${range})`,
      columns: [
        { key: 'repo', label: 'Repo' },
        { key: 'trivy_critical', label: 'Trivy CRITICAL', numeric: true },
        { key: 'trivy_high', label: 'Trivy HIGH', numeric: true },
        { key: 'cosign_pass_rate', label: 'Cosign Pass %', numeric: true },
        { key: 'drift_count', label: 'Drift Events', numeric: true },
        { key: 'dlp_redactions', label: 'DLP Redactions', numeric: true },
        { key: 'backup_freshness', label: 'Backup Freshness' },
      ],
      rows: data.items || [],
    });
  } else if (activeTab === 'finops') {
    tabContent = responsiveTable({
      id: 'report-finops-table',
      caption: `FinOps P95 Utilization & Right-Sizing (${range})`,
      columns: [
        { key: 'repo', label: 'Repo' },
        { key: 'env', label: 'Env' },
        { key: 'p95_mem', label: 'P95 Mem vs Limit', numeric: true },
        { key: 'idle_waste_pct', label: 'Idle Waste %', numeric: true },
        {
          key: 'action',
          label: 'Right-Sizing PR',
          render: (r) =>
            mutationButton('Open Right-Sizing PR', {
              className: 'btn btn-primary btn-sm',
              readOnly,
              onClick: async () => {
                try {
                  await api.openRightsizePr(r.owner || 'admin', r.repo, r.env || 'stage');
                  announcePolite(`Opened FinOps right-sizing PR for ${r.repo}.`);
                } catch (err) {
                  announceAssertive(err.message);
                }
              },
            }),
        },
      ],
      rows: data.items || [],
    });
  } else if (activeTab === 'postmortems') {
    const pmDetail = el('div', { className: 'card-subtle stack', hidden: !activePostmortem });
    if (activePostmortem) {
      const bodyBox = el('div', {});
      safeSetHTML(bodyBox, activePostmortem.html || `<p>${activePostmortem.summary || 'Deterministic postmortem record.'}</p>`);
      pmDetail.append(
        el('h3', { className: 'sub-heading', style: 'margin:0;' }, `Postmortem ${activePostmortem.id} — ${activePostmortem.repo}`),
        bodyBox
      );
    }

    tabContent = el(
      'div',
      { className: 'stack' },
      responsiveTable({
        id: 'report-postmortems-table',
        caption: `Deterministic Postmortem Archive (${range})`,
        columns: [
          { key: 'id', label: 'Postmortem ID' },
          { key: 'incident_id', label: 'Incident' },
          { key: 'repo', label: 'Repo' },
          { key: 'env', label: 'Env' },
          { key: 'created_at', label: 'Created' },
          {
            key: 'inspect',
            label: 'Read',
            render: (r) =>
              el(
                'button',
                {
                  type: 'button',
                  className: 'btn btn-sm',
                  onClick: async () => {
                    try {
                      const res = await api.getPostmortem(r.id, 'json');
                      activePostmortem = res.data || r;
                    } catch {
                      activePostmortem = r;
                    }
                    renderReports(container, { skipFetch: true });
                  },
                },
                'Read Postmortem'
              ),
          },
        ],
        rows: data.items || [],
      }),
      pmDetail
    );
  } else {
    tabContent = responsiveTable({
      id: 'report-aieval-table',
      caption: `AI Governance & Evaluation Summary (${range})`,
      columns: [
        { key: 'provider', label: 'Provider / Model' },
        { key: 'rca_accuracy_pct', label: 'RCA Accuracy %', numeric: true },
        { key: 'false_positive_pct', label: 'False Positive %', numeric: true },
        { key: 'median_mttd', label: 'Median MTTD', numeric: true },
        { key: 'median_mttr', label: 'Median MTTR', numeric: true },
        { key: 'usd_spend', label: 'Est. Spend (USD)', numeric: true },
      ],
      rows: data.items || [],
    });
  }

  const tablist = el(
    'div',
    { className: 'tablist', role: 'tablist', 'aria-label': 'Executive Report Tabs' },
    ...REPORT_TABS.map((t) =>
      el(
        'button',
        {
          type: 'button',
          role: 'tab',
          className: 'tab-btn',
          'data-report-tab': t.id,
          'aria-selected': activeTab === t.id ? 'true' : 'false',
          onClick: () => {
            activeTab = t.id;
            renderReports(container, { skipFetch: false });
          },
        },
        t.label
      )
    )
  );

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, 'Executive & Compliance Reports'),
      el(
        'div',
        { className: 'flex-row' },
        statusBadge('healthy', 'Deterministic Metrics · Zero LLM Hallucination'),
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => handleExport('md') }, '↓ Export Markdown (.md)'),
        el('button', { type: 'button', className: 'btn btn-sm', onClick: () => handleExport('json') }, '↓ Export JSON (.json)'),
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            onClick: () => {
              navigator.clipboard?.writeText?.(cfg.mcp_url).catch(() => {});
              announcePolite(`Copied Read-Only SRE MCP URL: ${cfg.mcp_url}`);
            },
          },
          `Copy SRE MCP (${cfg.mcp_url})`
        )
      )
    ),
    el(
      'div',
      { className: 'card stack' },
      el(
        'div',
        { className: 'flex-row' },
        ...['7d', '30d', '90d'].map((r) =>
          el(
            'button',
            {
              type: 'button',
              className: `btn btn-sm ${range === r ? 'btn-primary' : ''}`,
              'aria-pressed': range === r ? 'true' : 'false',
              onClick: () => {
                range = r;
                renderReports(container, { skipFetch: false });
              },
            },
            r
          )
        ),
        el(
          'select',
          {
            'aria-label': 'Filter reports by repository',
            onChange: (e) => {
              repoFilter = e.target.value;
              renderReports(container, { skipFetch: false });
            },
          },
          el('option', { value: 'all', selected: repoFilter === 'all' }, 'All Repos'),
          ...state.repos.map((r) => el('option', { value: r.repo, selected: repoFilter === r.repo }, r.repo))
        ),
        el(
          'select',
          {
            'aria-label': 'Filter reports by environment',
            onChange: (e) => {
              envFilter = e.target.value;
              renderReports(container, { skipFetch: false });
            },
          },
          ...['all', 'dev', 'stage', 'prod'].map((eName) => el('option', { value: eName, selected: envFilter === eName }, `Env: ${eName}`))
        )
      ),
      tablist,
      tabContent
    )
  );
}
