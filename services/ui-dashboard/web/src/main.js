/**
 * Application Entrypoint for services/ui-dashboard/web/
 * Hydrates dynamic AIOPS_BASE_DOMAIN config, mounts Shell, connects Router + KV Snapshot + SSE + Dead-Man's Switch.
 */

import './styles/main.css';
import { configureApiHooks } from './lib/api.js';
import { loadUiConfig } from './lib/config.js';
import { router } from './lib/router.js';
import { store } from './lib/store.js';
import { focusPageHeading } from './lib/a11y.js';
import { createShell, openAuthSessionDialog } from './components/shell.js';
import { renderOverview } from './views/overview.js';
import { renderPipeline } from './views/pipeline.js';
import { renderEnvironment } from './views/environment.js';
import { cleanupLogsView, renderLogs } from './views/logs.js';
import { renderCode } from './views/code.js';
import { renderGrafana } from './views/grafana.js';
import { renderIncidents } from './views/incidents.js';
import { renderReports } from './views/reports.js';
import { renderEvals } from './views/evals.js';

let activeRouteName = null;

function renderActiveRoute(mainEl, route, { isUpdate = false } = {}) {
  if (!isUpdate && activeRouteName === 'logs' && route.name !== 'logs') {
    cleanupLogsView();
  }
  activeRouteName = route.name;

  switch (route.name) {
    case 'overview':
      renderOverview(mainEl, { skipFetch: isUpdate });
      break;
    case 'pipeline':
      renderPipeline(mainEl, route.params, { skipFetch: isUpdate });
      break;
    case 'dev':
      renderEnvironment(mainEl, 'dev');
      break;
    case 'stage':
      renderEnvironment(mainEl, 'stage');
      break;
    case 'prod':
      renderEnvironment(mainEl, 'prod');
      break;
    case 'logs':
      if (!isUpdate) {
        renderLogs(mainEl, route.params, route.query);
      }
      break;
    case 'code':
      if (!isUpdate) {
        renderCode(mainEl, route.query);
      }
      break;
    case 'grafana':
      if (!isUpdate) {
        renderGrafana(mainEl, route.query);
      }
      break;
    case 'incidents':
      renderIncidents(mainEl, { skipFetch: isUpdate });
      break;
    case 'reports':
      renderReports(mainEl, { skipFetch: isUpdate });
      break;
    case 'evals':
      renderEvals(mainEl, { skipFetch: isUpdate });
      break;
    default:
      renderOverview(mainEl, { skipFetch: isUpdate });
  }

  if (!isUpdate) {
    document.title = route.title;
    focusPageHeading();
  }
}

export async function bootApp({ mountSelector = '#app', connectLive = true } = {}) {
  await loadUiConfig();

  configureApiHooks({
    onUnauthorized: () => openAuthSessionDialog(),
    getOperatorId: () => store.getState().auth.operatorId,
  });

  const mountEl = document.querySelector(mountSelector);
  if (!mountEl) return null;

  const shell = createShell(mountEl, {
    onRenderRoute: (mainEl, route, opts) => {
      renderActiveRoute(mainEl, route, opts);
      if (!opts?.isUpdate && connectLive) {
        store.connectSSE(route.streamScope);
      }
    },
  });

  router.start();
  renderActiveRoute(shell.mainEl, router.current, { isUpdate: false });

  if (connectLive) {
    await store.refreshSnapshot();
    store.startDeadmanWatcher();
    store.connectSSE(router.current.streamScope);
  }

  return { shell, router, store };
}

// Auto-boot in real browser documents (skipped when imported inside Vitest unit tests)
if (typeof document !== 'undefined' && !globalThis.__AIOPS_TEST_MODE__) {
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => {
      bootApp();
    });
  } else {
    bootApp();
  }
}
