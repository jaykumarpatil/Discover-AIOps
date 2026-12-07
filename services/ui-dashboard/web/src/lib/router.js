/**
 * Client-side History API SPA Router for all 11 canonical Discover-AIOps routes.
 */

export const ROUTES = [
  {
    name: 'overview',
    pattern: /^\/$/,
    title: () => 'Overview — AIOps Console',
    streamScope: () => ({ scope: 'overview' }),
  },
  {
    name: 'pipeline',
    pattern: /^\/repos\/([^/]+)\/([^/]+)\/pipeline\/?$/,
    params: ['owner', 'repo'],
    title: ({ owner, repo }) => `${owner}/${repo} Pipeline — AIOps Console`,
    streamScope: ({ owner, repo }) => ({ scope: 'pipeline', owner, repo }),
  },
  {
    name: 'logs',
    pattern: /^\/repos\/([^/]+)\/([^/]+)\/logs\/?$/,
    params: ['owner', 'repo'],
    title: ({ owner, repo }) => `${owner}/${repo} Logs — AIOps Console`,
    streamScope: ({ owner, repo }) => ({ scope: 'logs', owner, repo }),
  },
  {
    name: 'dev',
    pattern: /^\/dev\/?$/,
    title: () => 'Dev Environment — AIOps Console',
    streamScope: () => ({ scope: 'env', env: 'dev' }),
  },
  {
    name: 'stage',
    pattern: /^\/stage\/?$/,
    title: () => 'Stage Environment — AIOps Console',
    streamScope: () => ({ scope: 'env', env: 'stage' }),
  },
  {
    name: 'prod',
    pattern: /^\/prod\/?$/,
    title: () => 'Prod Environment — AIOps Console',
    streamScope: () => ({ scope: 'env', env: 'prod' }),
  },
  {
    name: 'code',
    pattern: /^\/code\/?$/,
    title: () => 'VS Code Workspace — AIOps Console',
    streamScope: () => ({ scope: 'code' }),
  },
  {
    name: 'grafana',
    pattern: /^\/grafana\/?$/,
    title: () => 'Grafana Observability — AIOps Console',
    streamScope: () => ({ scope: 'grafana' }),
  },
  {
    name: 'incidents',
    pattern: /^\/incidents\/?$/,
    title: () => 'Incidents & Causal RCA — AIOps Console',
    streamScope: () => ({ scope: 'incidents' }),
  },
  {
    name: 'reports',
    pattern: /^\/reports\/?$/,
    title: () => 'Executive Reports — AIOps Console',
    streamScope: () => ({ scope: 'reports' }),
  },
  {
    name: 'evals',
    pattern: /^\/evals\/?$/,
    title: () => 'AI Eval Scoreboard — AIOps Console',
    streamScope: () => ({ scope: 'evals' }),
  },
];

export function matchRoute(pathname = '/', search = '') {
  const cleanPath = pathname.split('?')[0] || '/';
  const query = new URLSearchParams(search || (pathname.includes('?') ? pathname.split('?')[1] : ''));

  for (const route of ROUTES) {
    const m = cleanPath.match(route.pattern);
    if (m) {
      const params = {};
      if (route.params) {
        route.params.forEach((key, idx) => {
          params[key] = decodeURIComponent(m[idx + 1]);
        });
      }
      return {
        name: route.name,
        path: cleanPath,
        params,
        query,
        title: route.title(params),
        streamScope: route.streamScope(params),
      };
    }
  }

  return {
    name: 'overview',
    path: '/',
    params: {},
    query,
    title: 'Overview — AIOps Console',
    streamScope: { scope: 'overview' },
  };
}

class Router {
  constructor() {
    this.listeners = new Set();
    this.current = matchRoute(
      typeof window !== 'undefined' ? window.location.pathname : '/',
      typeof window !== 'undefined' ? window.location.search : ''
    );
    this._onPopState = () => {
      this.current = matchRoute(window.location.pathname, window.location.search);
      this.emit();
    };
  }

  start() {
    window.addEventListener('popstate', this._onPopState);
  }

  stop() {
    window.removeEventListener('popstate', this._onPopState);
  }

  subscribe(fn) {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  navigate(to, { replace = false } = {}) {
    const url = new URL(to, window.location.origin);
    if (replace) {
      window.history.replaceState({}, '', `${url.pathname}${url.search}`);
    } else {
      window.history.pushState({}, '', `${url.pathname}${url.search}`);
    }
    this.current = matchRoute(url.pathname, url.search);
    this.emit();
  }

  emit() {
    if (typeof document !== 'undefined') {
      document.title = this.current.title;
    }
    for (const fn of this.listeners) {
      fn(this.current);
    }
  }
}

export const router = new Router();
