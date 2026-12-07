/**
 * Shared accessible UI primitives:
 * - Non-color redundant Status Badges (Color + Geometric Icon + Text Label)
 * - Responsive @container Data Tables
 * - Self-hosted Dark Mode (vs-dark compatible) Code & Diff Viewer
 * - Native <dialog> builder
 */

import { el } from '../lib/sanitize.js';
import { safeCloseDialog, wireNativeDialog } from '../lib/a11y.js';

const STATUS_META = {
  healthy: { icon: '✓', cls: 'status-healthy' },
  active: { icon: '✓', cls: 'status-healthy' },
  configured: { icon: '●', cls: 'status-dev' },
  canary: { icon: '◐', cls: 'status-canary' },
  rolling: { icon: '◐', cls: 'status-canary' },
  drift: { icon: '▲', cls: 'status-drift' },
  degraded: { icon: '▲', cls: 'status-drift' },
  warning: { icon: '▲', cls: 'status-drift' },
  critical: { icon: '✕', cls: 'status-critical' },
  blocked: { icon: '✕', cls: 'status-critical' },
  error: { icon: '✕', cls: 'status-critical' },
  intercepted: { icon: '⇄', cls: 'status-intercepted' },
  blank: { icon: '○', cls: 'status-neutral' },
  detached: { icon: '⊘', cls: 'status-neutral' },
  neutral: { icon: '○', cls: 'status-neutral' },
  dev: { icon: 'D', cls: 'status-dev' },
  stage: { icon: 'S', cls: 'status-stage' },
  prod: { icon: '🛡', cls: 'status-prod' },
  hitl: { icon: '🛡', cls: 'status-prod' },
};

export function statusBadge(kind, label) {
  const meta = STATUS_META[kind] || STATUS_META.neutral;
  return el(
    'span',
    { className: `status-badge ${meta.cls}` },
    el('span', { 'aria-hidden': 'true' }, meta.icon),
    el('span', {}, label)
  );
}

/**
 * Responsive semantic data table wrapped in a keyboard-scrollable region with @container query support.
 */
export function responsiveTable({ id, caption, columns, rows, emptyText = 'No records available.' }) {
  const capId = `${id}-caption`;
  const theadRow = el(
    'tr',
    {},
    ...columns.map((col) => el('th', { scope: 'col' }, col.label))
  );

  const tbodyRows =
    rows.length === 0
      ? [
          el(
            'tr',
            {},
            el('td', { colSpan: columns.length, className: 'muted' }, emptyText)
          ),
        ]
      : rows.map((row) =>
          el(
            'tr',
            {},
            ...columns.map((col, idx) => {
              const cellContent = typeof col.render === 'function' ? col.render(row) : (row[col.key] ?? '—');
              if (idx === 0) {
                return el('th', { scope: 'row' }, cellContent);
              }
              return el('td', { 'data-label': col.label, className: col.numeric ? 'tabular-nums' : '' }, cellContent);
            })
          )
        );

  return el(
    'div',
    {
      className: 'table-wrapper scroller',
      tabindex: '0',
      role: 'region',
      'aria-labelledby': capId,
    },
    el(
      'table',
      { className: 'data-table' },
      el('caption', { id: capId }, caption),
      el('thead', {}, theadRow),
      el('tbody', {}, ...tbodyRows)
    )
  );
}

/**
 * Self-hosted vs-dark compatible Code & Diff Viewer (zero external CDN dependencies).
 * Supports side-by-side and unified modes with file tree sidebar.
 */
export function codeDiffViewer({ files = [], initialMode = 'side-by-side', label = 'Code diff viewer' }) {
  const safeFiles =
    files.length > 0
      ? files
      : [{ path: 'No changes', original: '// No original content', modified: '// No modified content' }];

  let activeIdx = 0;
  let mode = initialMode;

  const container = el('div', { className: 'code-diff-viewer', role: 'region', 'aria-label': label });
  const bodyWrap = el('div', { className: 'code-diff-body scroller' });
  const modeBtn = el('button', { type: 'button', className: 'btn btn-sm' }, 'Switch to Unified');

  function renderPanes() {
    bodyWrap.replaceChildren();
    const file = safeFiles[activeIdx] || safeFiles[0];

    const fileList = el(
      'div',
      { className: 'code-diff-files' },
      el('div', { className: 'muted', style: 'margin-bottom:6px;font-weight:700;' }, `Files (${safeFiles.length})`),
      ...safeFiles.map((f, idx) =>
        el(
          'button',
          {
            type: 'button',
            className: `btn btn-sm ${idx === activeIdx ? 'btn-primary' : 'btn-ghost'}`,
            style: 'width:100%;justify-content:flex-start;margin-bottom:4px;',
            onClick: () => {
              activeIdx = idx;
              renderPanes();
            },
          },
          f.path
        )
      )
    );

    const origLines = String(file.original ?? '').split('\n');
    const modLines = String(file.modified ?? '').split('\n');
    const maxLen = Math.max(origLines.length, modLines.length);

    if (mode === 'unified') {
      const pane = el('div', { className: 'code-diff-panes unified' });
      for (let i = 0; i < maxLen; i += 1) {
        const o = origLines[i];
        const m = modLines[i];
        if (o === m) {
          pane.appendChild(el('div', { className: 'diff-line' }, `${String(i + 1).padStart(3, ' ')}   ${o ?? ''}`));
        } else {
          if (o !== undefined) {
            pane.appendChild(el('div', { className: 'diff-line diff-line-del' }, `${String(i + 1).padStart(3, ' ')} - ${o}`));
          }
          if (m !== undefined) {
            pane.appendChild(el('div', { className: 'diff-line diff-line-add' }, `${String(i + 1).padStart(3, ' ')} + ${m}`));
          }
        }
      }
      bodyWrap.append(fileList, pane);
    } else {
      const left = el('div', {});
      const right = el('div', {});
      for (let i = 0; i < maxLen; i += 1) {
        const o = origLines[i];
        const m = modLines[i];
        const changed = o !== m;
        left.appendChild(
          el(
            'div',
            { className: `diff-line ${changed && o !== undefined ? 'diff-line-del' : ''}` },
            `${String(i + 1).padStart(3, ' ')} ${o ?? ''}`
          )
        );
        right.appendChild(
          el(
            'div',
            { className: `diff-line ${changed && m !== undefined ? 'diff-line-add' : ''}` },
            `${String(i + 1).padStart(3, ' ')} ${m ?? ''}`
          )
        );
      }
      bodyWrap.append(fileList, el('div', { className: 'code-diff-panes' }, left, right));
    }
  }

  modeBtn.addEventListener('click', () => {
    mode = mode === 'side-by-side' ? 'unified' : 'side-by-side';
    modeBtn.textContent = mode === 'side-by-side' ? 'Switch to Unified' : 'Switch to Side-by-Side';
    renderPanes();
  });

  const toolbar = el(
    'div',
    { className: 'code-diff-toolbar' },
    el('span', { className: 'muted' }, 'Dark Mode Diff Viewer (vs-dark · self-hosted)'),
    modeBtn
  );

  renderPanes();
  container.append(toolbar, bodyWrap);
  return container;
}

/**
 * Native <dialog> modal builder (never adds redundant role="dialog" or aria-modal).
 */
export function createModalDialog({ id, title, lightDismiss = false, isDirty = null, onClose = null }) {
  const titleId = `${id}-title`;
  const bodyEl = el('div', { className: 'dialog-body scroller' });
  const footerEl = el('div', { className: 'dialog-footer' });

  const closeBtn = el(
    'button',
    {
      type: 'button',
      className: 'btn btn-sm btn-ghost',
      'aria-label': `Close ${title}`,
      onClick: () => safeCloseDialog(dialog, 'cancel'),
    },
    '✕'
  );

  const dialog = el(
    'dialog',
    {
      id,
      'aria-labelledby': titleId,
    },
    el('div', { className: 'dialog-header' }, el('h1', { id: titleId, className: 'dialog-title' }, title), closeBtn),
    bodyEl,
    footerEl
  );

  wireNativeDialog(dialog, { lightDismiss, isDirty, onClose });
  return { dialog, bodyEl, footerEl };
}

/**
 * Helper to create a mutation button that automatically respects the Dead-Man's Switch read-only state.
 */
export function mutationButton(label, { className = 'btn', readOnly = false, onClick, ...rest } = {}) {
  return el(
    'button',
    {
      type: 'button',
      className,
      'aria-disabled': readOnly ? 'true' : null,
      title: readOnly ? 'Unavailable while adk-orchestrator is unreachable' : rest.title || null,
      ...rest,
      onClick: (e) => {
        if (readOnly) {
          e.preventDefault();
          return;
        }
        onClick?.(e);
      },
    },
    label
  );
}
