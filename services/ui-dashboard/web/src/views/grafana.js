/**
 * Route `/grafana` — Embedded Dark Mode Grafana OSS with quick-switcher tabs
 * for all 4 exact GitOps-provisioned dashboard UIDs and dynamic AIOPS_BASE_DOMAIN.
 */

import { GRAFANA_DASHBOARDS, getGrafanaDashboardUrl, getUiConfig } from '../lib/config.js';
import { store } from '../lib/store.js';
import { el } from '../lib/sanitize.js';
import { announcePolite, togglePopoverElement } from '../lib/a11y.js';

export function renderGrafana(container, query) {
  const state = store.getState();
  const cfg = getUiConfig();

  let activeUid = query?.get('uid') || GRAFANA_DASHBOARDS[0].uid;
  if (!GRAFANA_DASHBOARDS.some((d) => d.uid === activeUid)) {
    activeUid = GRAFANA_DASHBOARDS[0].uid;
  }
  let selectedEnv = query?.get('env') || 'All';
  let selectedRepo = query?.get('repo') || 'All';
  let selectedRange = '1h';

  const activeDashboard = () => GRAFANA_DASHBOARDS.find((d) => d.uid === activeUid) || GRAFANA_DASHBOARDS[0];
  const buildSrc = () => getGrafanaDashboardUrl(activeUid, { env: selectedEnv, repo: selectedRepo, range: selectedRange });

  const iframe = el('iframe', {
    className: 'embed-iframe',
    src: buildSrc(),
    title: `Grafana — ${activeDashboard().title}`,
  });

  const directLink = el(
    'a',
    {
      href: buildSrc(),
      target: '_blank',
      rel: 'noopener noreferrer',
      className: 'btn btn-sm',
    },
    'Open Grafana ↗'
  );

  function updateIframe() {
    const src = buildSrc();
    iframe.src = src;
    iframe.title = `Grafana — ${activeDashboard().title}`;
    directLink.href = src;
  }

  const loginCmd = "kubectl -n observability get secret grafana-admin-secret -o jsonpath='{.data.admin-password}' | base64 -d";
  const helpPopover = el(
    'div',
    { id: 'grafana-login-help', popover: 'auto', className: 'anchored-overlay stack' },
    el('strong', {}, 'Grafana First-Visit Authenticated Login Help'),
    el('p', { className: 'secondary', style: 'margin:0;' }, 'Grafana runs with randomized grafana-admin-secret (zero anonymous access). Retrieve admin password:'),
    el('pre', { className: 'card-subtle mono', style: 'margin:0;white-space:pre-wrap;font-size:11px;' }, loginCmd),
    el(
      'div',
      { className: 'flex-row' },
      el(
        'button',
        {
          type: 'button',
          className: 'btn btn-sm btn-primary',
          onClick: () => {
            navigator.clipboard?.writeText?.(loginCmd).catch(() => {});
            announcePolite('Copied Grafana admin secret command.');
          },
        },
        'Copy Command'
      ),
      el('a', { href: `${cfg.grafana_url}/login`, target: '_blank', rel: 'noopener noreferrer', className: 'btn btn-sm' }, 'Open Grafana Login in New Tab ↗')
    )
  );

  const tablist = el(
    'div',
    { className: 'tablist', role: 'tablist', 'aria-label': 'Grafana Dashboard Tabs' },
    ...GRAFANA_DASHBOARDS.map((dash) =>
      el(
        'button',
        {
          type: 'button',
          role: 'tab',
          className: 'tab-btn',
          'data-grafana-uid': dash.uid,
          'aria-selected': activeUid === dash.uid ? 'true' : 'false',
          onClick: () => {
            activeUid = dash.uid;
            tablist.querySelectorAll('[role="tab"]').forEach((btn) => {
              btn.setAttribute('aria-selected', btn.getAttribute('data-grafana-uid') === activeUid ? 'true' : 'false');
            });
            updateIframe();
          },
        },
        dash.label
      )
    )
  );

  const filterBar = el(
    'div',
    { className: 'flex-row' },
    el('label', { className: 'field-label', for: 'graf-env', style: 'margin:0;' }, 'Env'),
    el(
      'select',
      {
        id: 'graf-env',
        onChange: (e) => {
          selectedEnv = e.target.value;
          updateIframe();
        },
      },
      ...['All', 'dev', 'stage', 'prod'].map((eName) => el('option', { value: eName, selected: selectedEnv === eName }, eName))
    ),
    el('label', { className: 'field-label', for: 'graf-repo', style: 'margin:0;' }, 'Repo'),
    el(
      'select',
      {
        id: 'graf-repo',
        onChange: (e) => {
          selectedRepo = e.target.value;
          updateIframe();
        },
      },
      el('option', { value: 'All', selected: selectedRepo === 'All' }, 'All'),
      ...state.repos.map((r) => el('option', { value: r.repo, selected: selectedRepo === r.repo }, r.repo))
    ),
    el('label', { className: 'field-label', for: 'graf-range', style: 'margin:0;' }, 'Range'),
    el(
      'select',
      {
        id: 'graf-range',
        onChange: (e) => {
          selectedRange = e.target.value;
          updateIframe();
        },
      },
      ...['15m', '1h', '6h', '24h', '7d'].map((rng) => el('option', { value: rng, selected: selectedRange === rng }, `Last ${rng}`))
    )
  );

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, `Grafana Observability (${cfg.grafana_url})`),
      el(
        'div',
        { className: 'flex-row' },
        el(
          'button',
          {
            type: 'button',
            className: 'btn btn-sm',
            popovertarget: 'grafana-login-help',
            onClick: () => togglePopoverElement(helpPopover),
          },
          'Grafana Login Help'
        ),
        helpPopover,
        directLink
      )
    ),
    el('div', { className: 'card stack' }, tablist, filterBar),
    el('div', { className: 'embed-frame-wrap' }, iframe)
  );
}
