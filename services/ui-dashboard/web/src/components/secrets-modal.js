/**
 * Write-Only App Secrets & App Config Modal (<dialog>).
 * SECURITY INVARIANT:
 * - GET renders ONLY key name, sha256_prefix, updated_at, updated_by (NEVER plaintext).
 * - Password inputs use type="password" autocomplete="off".
 * - Inputs and local variables are cleared immediately on 200/202 submit.
 * - On prod (202), renders HITL Pending Approval banner.
 */

import { api } from '../lib/api.js';
import { el } from '../lib/sanitize.js';
import { announcePolite, safeCloseDialog, safeShowModal } from '../lib/a11y.js';
import { createModalDialog, responsiveTable, statusBadge } from './ui.js';

export function openSecretsModal({ owner, repo, env, readOnly = false }) {
  // Remove any previously created modal with the same id
  const existing = document.getElementById('secrets-config-dialog');
  if (existing) existing.remove();

  let activeTab = 'secrets';
  let secretItems = [];
  let configEntries = {};
  let hitlBannerData = null;
  let statusMessage = '';
  let errorMessage = '';
  let keyInputEl = null;
  let valueInputEl = null;
  let reasonInputEl = null;

  const isDirty = () => Boolean((keyInputEl && keyInputEl.value) || (valueInputEl && valueInputEl.value));

  const { dialog, bodyEl, footerEl } = createModalDialog({
    id: 'secrets-config-dialog',
    title: `Write-Only Secrets & Config — ${owner}/${repo} (${env})`,
    lightDismiss: false,
    isDirty,
    onClose: () => {
      if (valueInputEl) valueInputEl.value = '';
      dialog.remove();
    },
  });

  function sanitizeSecretMetadata(items = []) {
    // Strictly whitelist metadata fields only; drop any accidental value/plaintext fields.
    return (Array.isArray(items) ? items : []).map((item) => ({
      key: String(item.key || ''),
      sha256_prefix: String(item.sha256_prefix || 'sha256:--------'),
      updated_at: String(item.updated_at || '—'),
      updated_by: String(item.updated_by || '—'),
    }));
  }

  async function loadData() {
    errorMessage = '';
    try {
      const [secRes, cfgRes] = await Promise.all([
        api.getSecrets(owner, repo, env),
        api.getConfig(owner, repo, env).catch(() => ({ data: { entries: {} } })),
      ]);
      secretItems = sanitizeSecretMetadata(secRes?.data?.items || []);
      configEntries = { ...(cfgRes?.data?.entries || {}) };
    } catch (err) {
      errorMessage = err.message || 'Failed to load secrets metadata.';
    }
    render();
  }

  function renderSecretsTab() {
    const wrap = el('div', { className: 'stack' });

    if (env === 'prod') {
      wrap.appendChild(
        el(
          'div',
          { className: 'callout callout-prod' },
          statusBadge('prod', 'Prod HITL Enforced'),
          ' Production secret changes queue an Authenticated HITL Approval (15m TTL). Values are staged in an unmounted K8s Secret (app-secrets-<repo>-pending-<approval_id>) — never stored in Postgres, JetStream, logs, or UI state.'
        )
      );
    }

    if (hitlBannerData) {
      wrap.appendChild(
        el(
          'div',
          { className: 'callout callout-prod', role: 'status', 'data-testid': 'prod-secrets-hitl-banner' },
          el('strong', {}, `HITL Pending Approval: ${hitlBannerData.approval_id}`),
          el(
            'div',
            { className: 'muted', style: 'margin-top:4px;' },
            `Staged Secret: ${hitlBannerData.staged_secret_name || 'app-secrets-pending'} · RV: ${hitlBannerData.resource_version || 'pending'} · Expires: ${hitlBannerData.expires_at || '15m'}`
          )
        )
      );
    }

    if (statusMessage) {
      wrap.appendChild(el('div', { className: 'callout callout-info', role: 'status' }, statusMessage));
    }
    if (errorMessage) {
      wrap.appendChild(el('div', { className: 'callout callout-danger', role: 'alert' }, errorMessage));
    }

    const table = responsiveTable({
      id: 'secrets-meta-table',
      caption: `Write-only secret fingerprints for ${owner}/${repo} in ${env} (plaintext never readable)`,
      emptyText: 'No secrets configured yet.',
      columns: [
        { key: 'key', label: 'Key Name', render: (r) => el('code', {}, r.key) },
        { key: 'sha256_prefix', label: 'Value Fingerprint', render: (r) => el('code', { className: 'tabular-nums' }, r.sha256_prefix) },
        { key: 'updated_at', label: 'Last Updated', numeric: true },
        { key: 'updated_by', label: 'Updated By' },
        {
          key: 'actions',
          label: 'Actions',
          render: (r) =>
            el(
              'div',
              { className: 'flex-row' },
              el(
                'button',
                {
                  type: 'button',
                  className: 'btn btn-sm',
                  'aria-disabled': readOnly ? 'true' : null,
                  onClick: () => {
                    if (readOnly) return;
                    if (keyInputEl) {
                      keyInputEl.value = r.key;
                      valueInputEl?.focus();
                    }
                  },
                },
                'Rotate'
              ),
              el(
                'button',
                {
                  type: 'button',
                  className: 'btn btn-sm btn-danger',
                  'aria-disabled': readOnly ? 'true' : null,
                  onClick: async () => {
                    if (readOnly) return;
                    try {
                      const res = await api.deleteSecret(owner, repo, env, r.key, 'Operator secret removal');
                      if (res.status === 202 && res.data?.approval_id) {
                        hitlBannerData = res.data;
                        statusMessage = `Queued HITL approval ${res.data.approval_id} to delete ${r.key}.`;
                      } else {
                        secretItems = secretItems.filter((item) => item.key !== r.key);
                        statusMessage = `Deleted secret ${r.key} from ${env}.`;
                      }
                      announcePolite(statusMessage);
                      render();
                    } catch (err) {
                      errorMessage = err.message;
                      render();
                    }
                  },
                },
                'Delete'
              )
            ),
        },
      ],
      rows: secretItems,
    });
    wrap.appendChild(table);

    keyInputEl = el('input', {
      id: 'secret-key-input',
      name: 'secret_key',
      type: 'text',
      pattern: '^[A-Z][A-Z0-9_]*$',
      placeholder: 'STRIPE_API_KEY',
      autocomplete: 'off',
      required: true,
    });
    valueInputEl = el('input', {
      id: 'secret-value-input',
      name: 'secret_value',
      type: 'password',
      autocomplete: 'off',
      placeholder: 'Enter write-only secret value',
      required: true,
    });
    reasonInputEl = el('input', {
      id: 'secret-reason-input',
      name: 'secret_reason',
      type: 'text',
      placeholder: 'Quarterly key rotation / ticket #123',
      required: true,
    });

    const form = el(
      'form',
      {
        className: 'card-subtle stack',
        onSubmit: async (e) => {
          e.preventDefault();
          if (readOnly) return;
          errorMessage = '';
          statusMessage = '';

          const k = keyInputEl.value.trim();
          let v = valueInputEl.value;
          const rsn = reasonInputEl.value.trim();
          if (!k || !v) return;

          try {
            const payload = { secrets: { [k]: v }, reason: rsn || 'Operator secret update' };
            // Clear local reference immediately after constructing payload
            v = '';
            const res = await api.putSecrets(owner, repo, env, payload);
            payload.secrets[k] = '';

            // Immediately clear DOM password inputs on 200 / 202
            keyInputEl.value = '';
            valueInputEl.value = '';
            reasonInputEl.value = '';

            if (res.status === 202 || res.data?.status === 'hitl_pending') {
              hitlBannerData = res.data;
              statusMessage = `HITL Pending Approval (${res.data?.approval_id || 'queued'}) created for ${k} in prod.`;
            } else {
              if (Array.isArray(res.data?.items)) {
                secretItems = sanitizeSecretMetadata(res.data.items);
              }
              statusMessage = `Secret ${k} applied to ${env} (write-only input cleared).`;
            }
            announcePolite(statusMessage);
            render();
          } catch (err) {
            errorMessage = err.message || 'Failed to save secret.';
            render();
          } finally {
            if (valueInputEl) valueInputEl.value = '';
          }
        },
      },
      el('h2', { className: 'sub-heading' }, 'Add or Rotate Write-Only Secret'),
      el(
        'div',
        { className: 'field-group' },
        el('label', { className: 'field-label', for: 'secret-key-input' }, 'Key Name (UPPER_SNAKE_CASE)'),
        keyInputEl
      ),
      el(
        'div',
        { className: 'field-group' },
        el('label', { className: 'field-label', for: 'secret-value-input' }, 'Secret Value (Write-Only)'),
        el('span', { id: 'secret-val-hint', className: 'field-hint' }, 'Never displayed after save; cleared immediately from DOM and memory.'),
        valueInputEl
      ),
      el(
        'div',
        { className: 'field-group' },
        el('label', { className: 'field-label', for: 'secret-reason-input' }, 'Audit Reason'),
        reasonInputEl
      ),
      el(
        'div',
        { className: 'flex-row' },
        el(
          'button',
          {
            type: 'submit',
            className: env === 'prod' ? 'btn btn-prod' : 'btn btn-primary',
            'aria-disabled': readOnly ? 'true' : null,
          },
          env === 'prod' ? 'Stage Secret for Prod HITL Approval' : `Save Secret to ${env}`
        )
      )
    );

    valueInputEl.setAttribute('aria-describedby', 'secret-val-hint');
    wrap.appendChild(form);
    return wrap;
  }

  function renderConfigTab() {
    const wrap = el('div', { className: 'stack' });
    const rows = Object.entries(configEntries).map(([k, v]) => ({ key: k, value: String(v) }));

    wrap.appendChild(
      responsiveTable({
        id: 'config-map-table',
        caption: `Non-sensitive App ConfigMap entries for ${owner}/${repo} in ${env}`,
        emptyText: 'No ConfigMap entries set.',
        columns: [
          { key: 'key', label: 'Key', render: (r) => el('code', {}, r.key) },
          { key: 'value', label: 'Value', render: (r) => el('code', {}, r.value) },
        ],
        rows,
      })
    );

    const cfgKey = el('input', { id: 'cfg-key', type: 'text', placeholder: 'LOG_LEVEL', required: true });
    const cfgVal = el('input', { id: 'cfg-val', type: 'text', placeholder: 'info', required: true });
    const cfgReason = el('input', { id: 'cfg-reason', type: 'text', placeholder: 'Tune logging verbosity', required: true });

    wrap.appendChild(
      el(
        'form',
        {
          className: 'card-subtle stack',
          onSubmit: async (e) => {
            e.preventDefault();
            if (readOnly) return;
            const next = { ...configEntries, [cfgKey.value.trim()]: cfgVal.value.trim() };
            try {
              const res = await api.putConfig(owner, repo, env, { entries: next, reason: cfgReason.value.trim() });
              if (res.status === 202) {
                hitlBannerData = res.data;
                statusMessage = `ConfigMap update queued for prod HITL (${res.data?.approval_id || 'pending'}).`;
              } else {
                configEntries = next;
                statusMessage = `App Config updated in ${env}.`;
              }
              cfgKey.value = '';
              cfgVal.value = '';
              cfgReason.value = '';
              announcePolite(statusMessage);
              render();
            } catch (err) {
              errorMessage = err.message;
              render();
            }
          },
        },
        el('h2', { className: 'sub-heading' }, 'Update App ConfigMap Entry'),
        el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'cfg-key' }, 'Config Key'), cfgKey),
        el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'cfg-val' }, 'Config Value'), cfgVal),
        el('div', { className: 'field-group' }, el('label', { className: 'field-label', for: 'cfg-reason' }, 'Audit Reason'), cfgReason),
        el('button', { type: 'submit', className: 'btn btn-primary', 'aria-disabled': readOnly ? 'true' : null }, 'Save Config Entry')
      )
    );
    return wrap;
  }

  function render() {
    bodyEl.replaceChildren();
    footerEl.replaceChildren();

    const tabs = el(
      'div',
      { className: 'tablist', role: 'tablist', 'aria-label': 'Secrets and Config tabs' },
      el(
        'button',
        {
          type: 'button',
          role: 'tab',
          className: 'tab-btn',
          'aria-selected': activeTab === 'secrets' ? 'true' : 'false',
          onClick: () => {
            activeTab = 'secrets';
            render();
          },
        },
        'Write-Only Secrets'
      ),
      el(
        'button',
        {
          type: 'button',
          role: 'tab',
          className: 'tab-btn',
          'aria-selected': activeTab === 'config' ? 'true' : 'false',
          onClick: () => {
            activeTab = 'config';
            render();
          },
        },
        'App Config (ConfigMap)'
      )
    );

    bodyEl.append(tabs, el('div', { style: 'margin-top:12px;' }, activeTab === 'secrets' ? renderSecretsTab() : renderConfigTab()));

    footerEl.appendChild(
      el(
        'button',
        {
          type: 'button',
          className: 'btn',
          onClick: () => safeCloseDialog(dialog, 'cancel'),
        },
        'Close'
      )
    );
  }

  document.body.appendChild(dialog);
  render();
  safeShowModal(dialog);
  loadData();

  return { dialog, reload: loadData };
}
