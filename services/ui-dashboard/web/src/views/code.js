/**
 * Route `/code` — Embedded Dark Mode openvscode-server with live workspace-sync status
 * and dynamic AIOPS_BASE_DOMAIN iframe resolution.
 */

import { getCodeWorkspaceUrl, getUiConfig } from '../lib/config.js';
import { store } from '../lib/store.js';
import { el } from '../lib/sanitize.js';
import { statusBadge } from '../components/ui.js';

export function renderCode(container, query) {
  const state = store.getState();
  const cfg = getUiConfig();
  const repoParam = query?.get('repo') || '';
  const branchParam = query?.get('branch') || '';

  const defaultRepo =
    repoParam || (state.repos[0] ? `${state.repos[0].owner}/${state.repos[0].repo}` : 'admin/workspace');
  let [owner, repo] = defaultRepo.split('/');
  if (!repo) {
    repo = owner;
    owner = 'admin';
  }

  let currentUrl = getCodeWorkspaceUrl(owner, repo, branchParam);
  const syncKey = `${owner}.${repo}`;
  const syncInfo = state.workspace_sync?.[syncKey] || { status: 'synced', sha: 'HEAD', updated_ago: '4s ago' };

  const tlsFallback = el(
    'div',
    { className: 'callout callout-warn flex-between', hidden: true, 'data-testid': 'code-tls-fallback' },
    el('span', {}, `If the embedded VS Code workspace did not load (untrusted local CA cert on ${cfg.code_url}), open it directly once to trust the certificate.`),
    el('a', { href: currentUrl, target: '_blank', rel: 'noopener noreferrer', className: 'btn btn-sm' }, `Open ${cfg.code_url} Directly ↗`)
  );

  const iframe = el('iframe', {
    className: 'embed-iframe',
    src: currentUrl,
    title: `OpenVSCode Server — ${owner}/${repo}`,
    allow: 'clipboard-read; clipboard-write',
  });

  let loaded = false;
  iframe.addEventListener('load', () => {
    loaded = true;
    tlsFallback.hidden = true;
  });
  setTimeout(() => {
    if (!loaded && document.body.contains(tlsFallback)) {
      tlsFallback.hidden = false;
    }
  }, 6000);

  const repoSelect = el(
    'select',
    {
      id: 'code-repo-select',
      'aria-label': 'Select VS Code workspace repository',
      onChange: (e) => {
        const [o, r] = e.target.value.split('/');
        owner = o;
        repo = r;
        currentUrl = getCodeWorkspaceUrl(owner, repo);
        iframe.src = currentUrl;
        iframe.title = `OpenVSCode Server — ${owner}/${repo}`;
      },
    },
    ...(state.repos.length > 0
      ? state.repos.map((r) => {
          const val = `${r.owner}/${r.repo}`;
          return el('option', { value: val, selected: val === `${owner}/${repo}` }, val);
        })
      : [el('option', { value: `${owner}/${repo}`, selected: true }, `${owner}/${repo}`)])
  );

  container.replaceChildren(
    el(
      'div',
      { className: 'page-header' },
      el('h1', { id: 'page-heading', tabindex: '-1', className: 'page-title' }, 'VS Code Dark Mode Workspace'),
      el(
        'div',
        { className: 'flex-row' },
        statusBadge(syncInfo.status === 'error' ? 'critical' : 'healthy', `workspace-sync: ${syncInfo.status || 'synced'} (${syncInfo.sha || 'HEAD'})`),
        el('span', { className: 'domain-chip' }, 'Zero K8s RBAC · Scoped Gitea PAT'),
        el('a', { href: currentUrl, target: '_blank', rel: 'noopener noreferrer', className: 'btn btn-sm' }, 'Pop Out ↗')
      )
    ),
    el(
      'div',
      { className: 'card flex-between' },
      el('div', { className: 'flex-row' }, el('label', { className: 'field-label', for: 'code-repo-select', style: 'margin:0;' }, 'Repository'), repoSelect),
      el('span', { className: 'muted mono', style: 'font-size:12px;' }, `Origin: ${cfg.code_url} · Theme: Default Dark Modern`)
    ),
    tlsFallback,
    el('div', { className: 'embed-frame-wrap' }, iframe)
  );
}
