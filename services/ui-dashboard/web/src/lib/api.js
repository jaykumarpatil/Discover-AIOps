/**
 * Canonical HTTP API client for services/ui-dashboard BFF & proxied adk-orchestrator endpoints.
 * Uses HttpOnly BFF session cookies (credentials: 'same-origin').
 * NEVER stores Bearer tokens in localStorage or sessionStorage.
 */

export const ERROR_CODES = Object.freeze({
  CHAOS_FORBIDDEN_IN_PROD: 'CHAOS_FORBIDDEN_IN_PROD',
  COSIGN_VERIFY_FAILED: 'COSIGN_VERIFY_FAILED',
  TRIVY_CRITICAL_BLOCK: 'TRIVY_CRITICAL_BLOCK',
  TIMEOUT_BUDGET_VIOLATION: 'TIMEOUT_BUDGET_VIOLATION',
  CONFLICT_RESOURCE_VERSION: 'CONFLICT_RESOURCE_VERSION',
  LEASE_LOCKED: 'LEASE_LOCKED',
  MERGE_CONFLICT: 'MERGE_CONFLICT',
  SYNC_TRAIN_BLOCKED: 'SYNC_TRAIN_BLOCKED',
  MIGRATION_CONFIRM_REQUIRED: 'MIGRATION_CONFIRM_REQUIRED',
  APPROVAL_EXPIRED: 'APPROVAL_EXPIRED',
  LLM_BUDGET_CAP_REACHED: 'LLM_BUDGET_CAP_REACHED',
  ROLLBACK_COOLDOWN_ACTIVE: 'ROLLBACK_COOLDOWN_ACTIVE',
});

export class ApiError extends Error {
  constructor(status, envelope = {}) {
    const errObj = envelope.error || envelope;
    const message = errObj.message || `Request failed with HTTP ${status}`;
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = errObj.code || `HTTP_${status}`;
    this.details = errObj.details || {};
    this.retryable = Boolean(errObj.retryable);
    this.traceId = errObj.trace_id || '';
  }
}

let unauthorizedHandler = null;
let operatorIdGetter = () => '';

export function configureApiHooks({ onUnauthorized, getOperatorId } = {}) {
  if (typeof onUnauthorized === 'function') unauthorizedHandler = onUnauthorized;
  if (typeof getOperatorId === 'function') operatorIdGetter = getOperatorId;
}

export async function apiRequest(path, { method = 'GET', body = undefined, headers = {}, signal } = {}) {
  const reqHeaders = {
    Accept: 'application/json',
    ...headers,
  };

  const opId = operatorIdGetter();
  if (opId && !reqHeaders['X-Operator-ID']) {
    reqHeaders['X-Operator-ID'] = opId;
  }

  let payload;
  if (body !== undefined) {
    reqHeaders['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }

  const res = await fetch(path, {
    method,
    credentials: 'same-origin',
    headers: reqHeaders,
    body: payload,
    signal,
  });

  if (res.status === 204) {
    return { status: 204, data: null };
  }

  const contentType = res.headers?.get?.('content-type') || '';
  let parsed = null;
  if (contentType.includes('application/json') || contentType === '') {
    try {
      parsed = await res.json();
    } catch {
      parsed = null;
    }
  } else {
    parsed = await res.text();
  }

  if (!res.ok) {
    const err = new ApiError(res.status, typeof parsed === 'object' && parsed ? parsed : { message: String(parsed || '') });
    if (res.status === 401 && typeof unauthorizedHandler === 'function') {
      unauthorizedHandler(err);
    }
    throw err;
  }

  return { status: res.status, data: parsed };
}

export const api = {
  // BFF Native
  getUiConfig: () => apiRequest('/api/v1/ui-config'),
  getSnapshot: () => apiRequest('/api/v1/state/snapshot'),
  createSession: ({ operator_id, token }) =>
    apiRequest('/api/v1/auth/session', { method: 'POST', body: { operator_id, token } }),
  deleteSession: () => apiRequest('/api/v1/auth/session', { method: 'DELETE' }),

  // Topology & Repo Lifecycle
  getTopology: (env = 'dev') => apiRequest(`/api/v1/topology?env=${encodeURIComponent(env)}`),
  discoverRepos: () => apiRequest('/api/v1/repos/discover'),
  createBlankRepo: (body) => apiRequest('/api/v1/repos/create', { method: 'POST', body }),
  addExistingRepo: (body) => apiRequest('/api/v1/repos', { method: 'POST', body }),
  removeRepo: (owner, repo, teardown = false) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}?teardown=${teardown ? 'true' : 'false'}`,
      { method: 'DELETE' }
    ),

  // Write-Only Secrets & App Config
  getSecrets: (owner, repo, env) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/secrets`),
  putSecrets: (owner, repo, env, { secrets, reason }) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/secrets`,
      { method: 'PUT', body: { secrets, reason } }
    ),
  deleteSecret: (owner, repo, env, key, reason) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/secrets/${encodeURIComponent(key)}`,
      { method: 'DELETE', body: { reason } }
    ),
  getConfig: (owner, repo, env) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/config`),
  putConfig: (owner, repo, env, { entries, reason }) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/config`,
      { method: 'PUT', body: { entries, reason } }
    ),

  // Pipeline, PRs, Commits, Sync Trains
  getPipeline: (owner, repo) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/pipeline`),
  getPullDiff: (owner, repo, index) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/pulls/${encodeURIComponent(index)}/diff`),
  mergePull: (owner, repo, index, body) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/pulls/${encodeURIComponent(index)}/merge`, {
      method: 'POST',
      body,
    }),
  closePull: (owner, repo, index, reason) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/pulls/${encodeURIComponent(index)}/close`, {
      method: 'POST',
      body: { reason },
    }),
  reviewPull: (owner, repo, index, body) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/pulls/${encodeURIComponent(index)}/review`, {
      method: 'POST',
      body,
    }),
  getCommitPreflight: (owner, repo, sha, targetEnv) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/commits/${encodeURIComponent(sha)}/preflight?target_env=${encodeURIComponent(targetEnv)}`
    ),
  promoteCommit: (owner, repo, sha, body) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/commits/${encodeURIComponent(sha)}/promote`, {
      method: 'POST',
      body,
    }),
  rollbackCommit: (owner, repo, sha, body) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/commits/${encodeURIComponent(sha)}/rollback`, {
      method: 'POST',
      body,
    }),
  commitAction: (owner, repo, sha, action, body) =>
    apiRequest(`/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/commits/${encodeURIComponent(sha)}/${encodeURIComponent(action)}`, {
      method: 'POST',
      body,
    }),
  syncTrainAction: (trainId, action, body) =>
    apiRequest(`/api/v1/sync-trains/${encodeURIComponent(trainId)}/${encodeURIComponent(action)}`, {
      method: 'POST',
      body,
    }),

  // Canaries, Drift, FinOps, Chaos, Profiler
  abortCanary: (owner, repo, env, canaryId, body) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/canaries/${encodeURIComponent(canaryId)}/abort`,
      { method: 'POST', body }
    ),
  reconcileDrift: (owner, repo, env, body) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/drift/reconcile`,
      { method: 'POST', body }
    ),
  openRightsizePr: (owner, repo, env) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/finops/rightsize-pr`,
      { method: 'POST', body: {} }
    ),
  injectChaos: (env, owner, repo, body) => {
    if (env === 'prod') {
      return Promise.reject(
        new ApiError(403, {
          error: {
            code: ERROR_CODES.CHAOS_FORBIDDEN_IN_PROD,
            message: 'Chaos fault injection is strictly forbidden in prod.',
          },
        })
      );
    }
    return apiRequest(
      `/api/v1/chaos/${encodeURIComponent(env)}/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}`,
      { method: 'POST', body }
    );
  },
  captureProfilerSnapshot: (owner, repo, env, body) =>
    apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/envs/${encodeURIComponent(env)}/profiler/snapshot`,
      { method: 'POST', body }
    ),

  // HITL Approvals & Prompts
  resolveApproval: (approvalId, action, body) =>
    apiRequest(`/api/v1/approvals/${encodeURIComponent(approvalId)}/${encodeURIComponent(action)}`, {
      method: 'POST',
      body,
    }),
  submitPrompt: (body) => apiRequest('/api/v1/prompts', { method: 'POST', body }),

  // Logs
  getLogTail: (owner, repo, params = {}) => {
    const qs = new URLSearchParams();
    if (params.env) qs.set('env', params.env);
    if (params.pod && params.pod !== 'all') qs.set('pod', params.pod);
    if (params.container) qs.set('container', params.container);
    qs.set('limit', String(params.limit || 200));
    qs.set('previous', params.previous ? 'true' : 'false');
    if (params.level && params.level !== 'ALL') qs.set('level', params.level);
    if (params.regex) qs.set('regex', params.regex);
    return apiRequest(
      `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/logs/tail?${qs.toString()}`
    );
  },

  // Incidents & Feedback
  getIncidents: (params = {}) => {
    const qs = new URLSearchParams();
    if (params.status) qs.set('status', params.status);
    if (params.env) qs.set('env', params.env);
    if (params.chaos_only) qs.set('chaos_only', 'true');
    return apiRequest(`/api/v1/incidents?${qs.toString()}`);
  },
  submitIncidentFeedback: (incidentId, body) =>
    apiRequest(`/api/v1/incidents/${encodeURIComponent(incidentId)}/feedback`, {
      method: 'POST',
      body,
    }),

  // Reports & Evals
  getReport: (tab, { range = '30d', env = 'all', repo = 'all', format = 'json' } = {}) => {
    const qs = new URLSearchParams({ range, env, repo, format });
    return apiRequest(`/api/v1/reports/${encodeURIComponent(tab)}?${qs.toString()}`);
  },
  getPostmortem: (id, format = 'json') =>
    apiRequest(`/api/v1/reports/postmortem/${encodeURIComponent(id)}?format=${encodeURIComponent(format)}`),
  getEvals: (range = '30d') => apiRequest(`/api/v1/evals?range=${encodeURIComponent(range)}`),
  runEval: (body = {}) => apiRequest('/api/v1/evals/run', { method: 'POST', body }),
};
