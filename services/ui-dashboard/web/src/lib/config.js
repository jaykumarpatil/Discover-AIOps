/**
 * Runtime configuration loader for AIOPS_BASE_DOMAIN and dynamic URLs.
 * Zero hardcoded domain literals anywhere in the frontend bundle.
 */

export const GRAFANA_DASHBOARDS = [
  {
    uid: 'aiops-rollout-progress',
    label: '1. Rollout & Platform',
    title: 'AIOps Rollout & Platform Progress',
  },
  {
    uid: 'aiops-loki-logs',
    label: '2. Multi-Repo Logs (Loki)',
    title: 'Multi-Repo Log & Trace Explorer (Loki)',
  },
  {
    uid: 'aiops-network-traffic',
    label: '3. Network Traffic',
    title: 'Network & East-West Traffic Monitor',
  },
  {
    uid: 'aiops-contract-health',
    label: '4. Contracts',
    title: 'Service-to-Service Contract Health',
  },
];

export const HEALTH_KEYS = [
  { key: 'adk-orchestrator', label: 'Orchestrator' },
  { key: 'a2a-sync-agent', label: 'A2A Sync' },
  { key: 'incident-engine', label: 'Incident Eng' },
  { key: 'nats_raft', label: 'NATS Raft' },
  { key: 'storage_status', label: 'Storage HA' },
  { key: 'backup_status', label: 'Backup' },
  { key: 'tls_expiry', label: 'TLS CA' },
];

function inferHostDomain() {
  if (typeof window === 'undefined' || !window.location?.hostname) {
    return 'localhost';
  }
  const host = window.location.hostname;
  if (host.startsWith('ui.') && host.length > 3) {
    return host.slice(3);
  }
  return host || 'localhost';
}

function stripTrailingSlash(url) {
  return String(url || '').replace(/\/+$/, '');
}

export function normalizeConfig(raw = {}) {
  const baseDomain = (raw.base_domain || raw.baseDomain || inferHostDomain()).trim();
  const nestedUrls = raw.urls || {};

  const uiUrl = stripTrailingSlash(raw.ui_url || nestedUrls.ui || `https://ui.${baseDomain}`);
  const giteaUrl = stripTrailingSlash(raw.gitea_url || nestedUrls.gitea || `https://gitea.${baseDomain}`);
  const codeUrl = stripTrailingSlash(raw.code_url || nestedUrls.code || `https://code.${baseDomain}`);
  const grafanaUrl = stripTrailingSlash(raw.grafana_url || nestedUrls.grafana || `https://grafana.${baseDomain}`);
  const mcpUrl = stripTrailingSlash(raw.mcp_url || nestedUrls.mcp || `${uiUrl}/mcp`);

  const rawEnvUrls = raw.env_urls || {};
  const envUrls = {
    dev: stripTrailingSlash(rawEnvUrls.dev || `https://dev.${baseDomain}`),
    stage: stripTrailingSlash(rawEnvUrls.stage || `https://stage.${baseDomain}`),
    prod: stripTrailingSlash(rawEnvUrls.prod || `https://prod.${baseDomain}`),
  };

  const llmByEnv = {
    dev: raw.llm_by_env?.dev || 'LM Studio (Qwen 4)',
    stage: raw.llm_by_env?.stage || 'Google Gemini',
    prod: raw.llm_by_env?.prod || 'Google Gemini',
  };

  return {
    base_domain: baseDomain,
    profile: raw.profile || 'ha',
    gitea_url: giteaUrl,
    code_url: codeUrl,
    grafana_url: grafanaUrl,
    ui_url: uiUrl,
    mcp_url: mcpUrl,
    env_urls: envUrls,
    urls: {
      ui: uiUrl,
      gitea: giteaUrl,
      code: codeUrl,
      grafana: grafanaUrl,
      mcp: mcpUrl,
    },
    llm_by_env: llmByEnv,
  };
}

let activeConfig = normalizeConfig({});

export function readInlineConfig() {
  if (typeof document === 'undefined') return {};
  const tag = document.getElementById('aiops-config');
  if (!tag || !tag.textContent) return {};
  try {
    const parsed = JSON.parse(tag.textContent.trim());
    return parsed && typeof parsed === 'object' ? parsed : {};
  } catch {
    return {};
  }
}

export function setUiConfig(raw) {
  activeConfig = normalizeConfig(raw);
  return activeConfig;
}

export function getUiConfig() {
  return activeConfig;
}

export async function loadUiConfig(fetchImpl = globalThis.fetch) {
  const inline = readInlineConfig();
  if (Object.keys(inline).length > 0) {
    activeConfig = normalizeConfig(inline);
  } else {
    activeConfig = normalizeConfig({});
  }

  if (typeof fetchImpl === 'function') {
    try {
      const res = await fetchImpl('/api/v1/ui-config', {
        credentials: 'same-origin',
        headers: { Accept: 'application/json' },
      });
      if (res && res.ok) {
        const remote = await res.json();
        activeConfig = normalizeConfig({ ...inline, ...remote });
      }
    } catch {
      // Keep inline or inferred host config when offline or BFF not yet reachable
    }
  }
  return activeConfig;
}

export function getEnvServiceUrl(env, repo) {
  const cfg = getUiConfig();
  const base = cfg.env_urls[env] || `https://${env}.${cfg.base_domain}`;
  return `${stripTrailingSlash(base)}/${encodeURIComponent(repo)}/`;
}

export function getGiteaRepoUrl(owner, repo) {
  const cfg = getUiConfig();
  return `${cfg.gitea_url}/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}`;
}

export function getCodeWorkspaceUrl(owner, repo, branch = '') {
  const cfg = getUiConfig();
  const folder = owner && repo ? `/home/workspace/${owner}/${repo}` : '/home/workspace';
  const params = new URLSearchParams({ folder, theme: 'dark' });
  if (branch) params.set('branch', branch);
  return `${cfg.code_url}/?${params.toString()}`;
}

export function getGrafanaDashboardUrl(uid, { env = 'All', repo = 'All', range = '1h' } = {}) {
  const cfg = getUiConfig();
  const params = new URLSearchParams({
    theme: 'dark',
    kiosk: 'tv',
    from: `now-${range}`,
    to: 'now',
  });
  if (env && env !== 'All') params.set('var-env', env);
  if (repo && repo !== 'All') params.set('var-repo', repo);
  return `${cfg.grafana_url}/d/${encodeURIComponent(uid)}?${params.toString()}`;
}

export function getGrafanaLokiUrl({ env = 'dev', owner = '', repo = '', pod = '', regex = '' } = {}) {
  const cfg = getUiConfig();
  const selectors = [`env="${env}"`];
  if (owner) selectors.push(`owner="${owner}"`);
  if (repo) selectors.push(`repo="${repo}"`);
  if (pod && pod !== 'all') selectors.push(`pod=~"${pod}"`);
  let expr = `{${selectors.join(', ')}}`;
  if (regex) {
    expr += ` |~ "${regex.replaceAll('"', '\\"')}"`;
  }
  const panes = JSON.stringify({
    a: {
      datasource: 'loki',
      queries: [{ refId: 'A', expr }],
      range: { from: 'now-1h', to: 'now' },
    },
  });
  const params = new URLSearchParams({
    theme: 'dark',
    schemaVersion: '1',
    panes,
  });
  return `${cfg.grafana_url}/explore?${params.toString()}`;
}
