/**
 * Reactive central state store + SSE client + Independent Dead-Man's Switch watcher.
 * SECURITY INVARIANT: Never stores Bearer tokens or plaintext secrets in memory,
 * localStorage, or sessionStorage.
 */

import { api } from './api.js';
import { announceAssertive, announcePolite } from './a11y.js';

export function createInitialState() {
  return {
    loading: true,
    headSeq: 0,
    sseStatus: 'connecting', // 'live' | 'reconnecting' | 'connecting' | 'offline'
    sseRetrySeconds: 0,
    auth: {
      authenticated: false,
      operatorId: 'operator',
    },
    deadman: {
      status: 'healthy', // 'healthy' | 'unreachable'
      last_beat_unix: Math.floor(Date.now() / 1000),
      stale_seconds: 0,
      last_seen_iso: new Date().toISOString(),
    },
    health: {},
    repos: [],
    deployments: {},
    canaries: {},
    drift: {},
    intercepts: {},
    approvals: [],
    sync_trains: [],
    open_incidents: [],
    workspace_sync: {},
    leases: {},
    promptRun: null,
  };
}

class AppStore {
  constructor() {
    this.state = createInitialState();
    this.listeners = new Set();
    this.eventListeners = new Map();
    this.eventSource = null;
    this.reconnectTimer = null;
    this.reconnectAttempt = 0;
    this.deadmanTimer = null;
    this.activeStreamParams = { scope: 'overview' };
    this.lastDeadmanStatus = 'healthy';
  }

  getState() {
    return this.state;
  }

  isReadOnlyDegraded() {
    return this.state.deadman.status === 'unreachable' || this.state.deadman.stale_seconds > 30;
  }

  subscribe(fn) {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  onEvent(eventName, fn) {
    if (!this.eventListeners.has(eventName)) {
      this.eventListeners.set(eventName, new Set());
    }
    this.eventListeners.get(eventName).add(fn);
    return () => this.eventListeners.get(eventName)?.delete(fn);
  }

  emitEvent(eventName, payload) {
    const handlers = this.eventListeners.get(eventName);
    if (!handlers) return;
    for (const fn of handlers) {
      try {
        fn(payload);
      } catch {
        // Isolate subscriber errors
      }
    }
  }

  notify() {
    for (const fn of this.listeners) {
      try {
        fn(this.state);
      } catch {
        // Isolate listener errors
      }
    }
  }

  reset(seed = null) {
    this.stopSSE();
    this.stopDeadmanWatcher();
    this.state = createInitialState();
    this.lastDeadmanStatus = 'healthy';
    if (seed) {
      this.applySnapshot(seed);
    }
    this.notify();
  }

  setAuth({ authenticated, operatorId }) {
    this.state.auth = {
      authenticated: Boolean(authenticated),
      operatorId: operatorId || this.state.auth.operatorId || 'operator',
    };
    this.notify();
  }

  applySnapshot(snapshot = {}) {
    if (!snapshot || typeof snapshot !== 'object') return;
    this.state.loading = false;
    if (typeof snapshot.head_seq === 'number') this.state.headSeq = snapshot.head_seq;
    if (snapshot.health) this.state.health = { ...snapshot.health };
    if (Array.isArray(snapshot.repos)) this.state.repos = [...snapshot.repos];
    if (snapshot.deployments) this.state.deployments = { ...snapshot.deployments };
    if (snapshot.canaries) this.state.canaries = { ...snapshot.canaries };
    if (snapshot.drift) this.state.drift = { ...snapshot.drift };
    if (snapshot.intercepts) this.state.intercepts = { ...snapshot.intercepts };
    if (Array.isArray(snapshot.approvals)) this.state.approvals = [...snapshot.approvals];
    if (Array.isArray(snapshot.sync_trains)) this.state.sync_trains = [...snapshot.sync_trains];
    if (Array.isArray(snapshot.open_incidents)) this.state.open_incidents = [...snapshot.open_incidents];
    if (snapshot.workspace_sync) this.state.workspace_sync = { ...snapshot.workspace_sync };
    if (snapshot.leases) this.state.leases = { ...snapshot.leases };

    if (snapshot.deadman) {
      this.updateDeadman(snapshot.deadman);
    } else if (snapshot.health?.['adk-orchestrator']) {
      const orch = snapshot.health['adk-orchestrator'];
      const nowSec = Math.floor(Date.now() / 1000);
      const lastBeat = orch.last_beat_unix ?? nowSec;
      const stale = typeof orch.stale_seconds === 'number' ? orch.stale_seconds : Math.max(0, nowSec - lastBeat);
      this.updateDeadman({
        status: stale > 30 || orch.status === 'unreachable' ? 'unreachable' : 'healthy',
        last_beat_unix: lastBeat,
        stale_seconds: stale,
      });
    } else {
      this.notify();
    }
  }

  updateDeadman(deadman = {}) {
    const nowSec = Math.floor(Date.now() / 1000);
    const lastBeat =
      typeof deadman.last_beat_unix === 'number'
        ? deadman.last_beat_unix
        : this.state.deadman.last_beat_unix || nowSec;
    const computedStale =
      typeof deadman.stale_seconds === 'number' ? deadman.stale_seconds : Math.max(0, nowSec - lastBeat);
    const isUnreachable = deadman.status === 'unreachable' || computedStale > 30;
    const nextStatus = isUnreachable ? 'unreachable' : 'healthy';

    this.state.deadman = {
      status: nextStatus,
      last_beat_unix: lastBeat,
      stale_seconds: computedStale,
      last_seen_iso: new Date(lastBeat * 1000).toISOString(),
    };

    if (nextStatus === 'unreachable' && this.lastDeadmanStatus !== 'unreachable') {
      announceAssertive(
        `Alert: Control plane orchestrator unreachable for ${computedStale} seconds. Mutations paused; read-only KV snapshot active.`
      );
    } else if (nextStatus === 'healthy' && this.lastDeadmanStatus === 'unreachable') {
      announcePolite('Control plane orchestrator heartbeat restored.');
    }

    this.lastDeadmanStatus = nextStatus;
    this.notify();
  }

  /**
   * Independent Dead-Man's Switch check (runs every 5s; triggers > 30s).
   */
  evaluateHeartbeat(nowUnix = Math.floor(Date.now() / 1000)) {
    const orch = this.state.health?.['adk-orchestrator'];
    const lastBeat = orch?.last_beat_unix ?? this.state.deadman.last_beat_unix;
    if (!lastBeat) return;
    const age = Math.max(0, nowUnix - lastBeat);
    const nextStatus = age > 30 ? 'unreachable' : 'healthy';
    if (
      nextStatus !== this.state.deadman.status ||
      (nextStatus === 'unreachable' && age !== this.state.deadman.stale_seconds)
    ) {
      this.updateDeadman({
        status: nextStatus,
        last_beat_unix: lastBeat,
        stale_seconds: age,
      });
    }
  }

  startDeadmanWatcher() {
    this.stopDeadmanWatcher();
    this.deadmanTimer = setInterval(() => {
      this.evaluateHeartbeat();
    }, 5000);
  }

  stopDeadmanWatcher() {
    if (this.deadmanTimer) {
      clearInterval(this.deadmanTimer);
      this.deadmanTimer = null;
    }
  }

  async refreshSnapshot() {
    try {
      const { data } = await api.getSnapshot();
      if (data) {
        this.applySnapshot(data);
      }
      return data;
    } catch {
      this.state.loading = false;
      this.notify();
      return null;
    }
  }

  connectSSE(params = {}) {
    this.activeStreamParams = { ...params };
    this.stopSSE();

    if (typeof EventSource === 'undefined') {
      this.state.sseStatus = 'offline';
      this.notify();
      return;
    }

    const qs = new URLSearchParams();
    qs.set('scope', params.scope || 'overview');
    if (params.env) qs.set('env', params.env);
    if (params.owner) qs.set('owner', params.owner);
    if (params.repo) qs.set('repo', params.repo);
    if (this.state.headSeq > 0) qs.set('last_seq', String(this.state.headSeq));

    this.state.sseStatus = 'connecting';
    this.notify();

    try {
      const es = new EventSource(`/api/v1/events/stream?${qs.toString()}`);
      this.eventSource = es;

      es.onopen = () => {
        this.reconnectAttempt = 0;
        this.state.sseStatus = 'live';
        this.state.sseRetrySeconds = 0;
        this.notify();
      };

      const bind = (type, handler) => {
        es.addEventListener(type, (evt) => {
          if (evt.lastEventId) {
            const parsedId = Number(evt.lastEventId);
            if (!Number.isNaN(parsedId) && parsedId > this.state.headSeq) {
              this.state.headSeq = parsedId;
            }
          }
          let data = null;
          try {
            data = evt.data ? JSON.parse(evt.data) : null;
          } catch {
            data = { raw: evt.data };
          }
          handler(data);
        });
      };

      bind('deadman_state', (data) => {
        if (data) this.updateDeadman(data);
      });

      bind('health.updated', (data) => {
        if (data?.key) {
          this.state.health = { ...this.state.health, [data.key]: data };
          if (data.key === 'adk-orchestrator') {
            this.updateDeadman({
              status: data.status === 'unreachable' || (data.stale_seconds ?? 0) > 30 ? 'unreachable' : 'healthy',
              last_beat_unix: data.last_beat_unix ?? Math.floor(Date.now() / 1000),
              stale_seconds: data.stale_seconds ?? 0,
            });
          } else {
            this.notify();
          }
        }
      });

      bind('repo.state_changed', (data) => {
        if (!data?.owner || !data?.repo) return;
        const idx = this.state.repos.findIndex((r) => r.owner === data.owner && r.repo === data.repo);
        if (idx >= 0) {
          this.state.repos[idx] = { ...this.state.repos[idx], ...data };
        } else {
          this.state.repos.push(data);
        }
        this.notify();
      });

      bind('deployment.updated', (data) => {
        if (data?.key) {
          this.state.deployments = { ...this.state.deployments, [data.key]: data };
          this.notify();
        }
      });

      bind('canary.progressed', (data) => {
        if (data?.key) {
          this.state.canaries = { ...this.state.canaries, [data.key]: data };
          announcePolite(
            `${data.repo || data.key} ${data.env || ''} canary advanced to ${data.canary_weight ?? data.weight ?? 0} percent.`,
            { coalesceMs: 300 }
          );
          this.notify();
        }
      });

      bind('drift.detected', (data) => {
        if (data?.key) {
          this.state.drift = { ...this.state.drift, [data.key]: data };
          this.notify();
        }
      });

      bind('intercept.changed', (data) => {
        if (data?.key) {
          if (data.active === false) {
            const copy = { ...this.state.intercepts };
            delete copy[data.key];
            this.state.intercepts = copy;
          } else {
            this.state.intercepts = { ...this.state.intercepts, [data.key]: data };
          }
          this.notify();
        }
      });

      bind('approval.created', (data) => {
        if (!data?.approval_id) return;
        this.state.approvals = [
          data,
          ...this.state.approvals.filter((a) => a.approval_id !== data.approval_id),
        ];
        announceAssertive(
          `Production approval required: ${data.action || 'Mutation'} ${data.repo || ''}. Expires in 15 minutes.`
        );
        this.notify();
      });

      bind('approval.resolved', (data) => {
        if (!data?.approval_id) return;
        this.state.approvals = this.state.approvals.filter((a) => a.approval_id !== data.approval_id);
        this.notify();
      });

      bind('sync_train.updated', (data) => {
        if (!data?.train_id) return;
        this.state.sync_trains = [
          data,
          ...this.state.sync_trains.filter((t) => t.train_id !== data.train_id),
        ];
        this.notify();
      });

      bind('incident.updated', (data) => {
        if (!data?.id) return;
        this.state.open_incidents = [
          data,
          ...this.state.open_incidents.filter((i) => i.id !== data.id),
        ];
        this.emitEvent('incident.updated', data);
        this.notify();
      });

      bind('prompt.step', (data) => {
        this.emitEvent('prompt.step', data);
      });

      bind('log.line', (data) => {
        this.emitEvent('log.line', data);
      });

      bind('eval.completed', (data) => {
        this.emitEvent('eval.completed', data);
      });

      bind('resync_required', () => {
        this.refreshSnapshot();
      });

      es.onerror = () => {
        es.close();
        this.eventSource = null;
        this.scheduleReconnect();
      };
    } catch {
      this.scheduleReconnect();
    }
  }

  scheduleReconnect() {
    clearTimeout(this.reconnectTimer);
    const baseDelay = Math.min(30, Math.pow(2, this.reconnectAttempt));
    const jitter = Math.max(1, Math.round(Math.random() * baseDelay));
    this.reconnectAttempt = Math.min(this.reconnectAttempt + 1, 5);
    this.state.sseStatus = 'reconnecting';
    this.state.sseRetrySeconds = jitter;
    this.notify();

    this.reconnectTimer = setTimeout(() => {
      this.connectSSE(this.activeStreamParams);
    }, jitter * 1000);
  }

  reconnectNow() {
    clearTimeout(this.reconnectTimer);
    this.reconnectAttempt = 0;
    this.connectSSE(this.activeStreamParams);
  }

  stopSSE() {
    clearTimeout(this.reconnectTimer);
    this.reconnectTimer = null;
    if (this.eventSource) {
      this.eventSource.close();
      this.eventSource = null;
    }
  }
}

export const store = new AppStore();
