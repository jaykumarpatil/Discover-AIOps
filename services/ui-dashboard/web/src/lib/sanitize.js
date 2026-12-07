/**
 * Safe DOM construction, Sanitizer API (setHTML) with lazy DOMPurify fallback,
 * and DLP redaction chip highlighting.
 */

export const DLP_TOKEN_REGEX = /\[REDACTED:(SECRET|PII)(?::[A-Z_]+)?\]/g;

let domPurifyPromise = null;

function loadDOMPurify() {
  domPurifyPromise ??= import('dompurify').then((mod) => mod.default ?? mod);
  return domPurifyPromise;
}

const ALLOWED_RICH_ELEMENTS = [
  'p',
  'br',
  'b',
  'i',
  'strong',
  'em',
  'code',
  'pre',
  'ul',
  'ol',
  'li',
  'h2',
  'h3',
  'h4',
  'blockquote',
  'span',
];

const ALLOWED_RICH_ATTRS = ['class'];

/**
 * Safely renders untrusted HTML (e.g. Postmortem markdown-to-HTML or ADK RCA summaries)
 * using native Element.prototype.setHTML() when available, falling back to lazy DOMPurify.
 */
export async function safeSetHTML(targetEl, html) {
  if (!targetEl) return;
  const input = String(html ?? '');

  if (typeof Element !== 'undefined' && 'setHTML' in Element.prototype) {
    targetEl.setHTML(input, {
      sanitizer: {
        elements: ALLOWED_RICH_ELEMENTS,
        attributes: ALLOWED_RICH_ATTRS,
      },
    });
    return;
  }

  const DOMPurify = await loadDOMPurify();
  const cleaned = DOMPurify.sanitize(input, {
    ALLOWED_TAGS: [...ALLOWED_RICH_ELEMENTS, '#text'],
    ALLOWED_ATTR: ALLOWED_RICH_ATTRS,
    ALLOW_ARIA_ATTR: false,
    ALLOW_DATA_ATTR: false,
    KEEP_CONTENT: false,
  });
  targetEl.innerHTML = cleaned;
}

/**
 * Highlights canonical DLP redaction markers ([REDACTED:SECRET], [REDACTED:PII:EMAIL], etc.)
 * as accessible non-alarm chips without using innerHTML.
 */
export function renderDlpText(text) {
  const frag = document.createDocumentFragment();
  const str = String(text ?? '');
  DLP_TOKEN_REGEX.lastIndex = 0;

  let lastIndex = 0;
  let match = DLP_TOKEN_REGEX.exec(str);
  while (match !== null) {
    if (match.index > lastIndex) {
      frag.appendChild(document.createTextNode(str.slice(lastIndex, match.index)));
    }
    const chip = document.createElement('span');
    chip.className = 'dlp-chip';
    chip.setAttribute('data-dlp-category', match[1]);
    chip.textContent = match[0];
    frag.appendChild(chip);

    lastIndex = match.index + match[0].length;
    match = DLP_TOKEN_REGEX.exec(str);
  }

  if (lastIndex < str.length) {
    frag.appendChild(document.createTextNode(str.slice(lastIndex)));
  }
  return frag;
}

/**
 * Declarative safe DOM element factory (never uses innerHTML or inline event attributes).
 */
export function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  if (attrs && typeof attrs === 'object') {
    for (const [key, value] of Object.entries(attrs)) {
      if (value === undefined || value === null || value === false) continue;
      if (key === 'className' || key === 'class') {
        node.className = String(value);
      } else if (key === 'dataset' && typeof value === 'object') {
        for (const [dk, dv] of Object.entries(value)) {
          if (dv !== undefined && dv !== null) {
            node.dataset[dk] = String(dv);
          }
        }
      } else if (key.startsWith('on') && typeof value === 'function') {
        node.addEventListener(key.slice(2).toLowerCase(), value);
      } else if (value === true) {
        node.setAttribute(key, '');
      } else {
        node.setAttribute(key, String(value));
      }
    }
  }

  for (const child of children.flat(Infinity)) {
    if (child === undefined || child === null || child === false) continue;
    if (child instanceof Node) {
      node.appendChild(child);
    } else {
      node.appendChild(document.createTextNode(String(child)));
    }
  }
  return node;
}

/**
 * Safely creates SVG elements with proper namespace.
 */
export function svgEl(tag, attrs = {}, ...children) {
  const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [key, value] of Object.entries(attrs || {})) {
    if (value !== undefined && value !== null && value !== false) {
      node.setAttribute(key, String(value));
    }
  }
  for (const child of children.flat(Infinity)) {
    if (child === undefined || child === null || child === false) continue;
    if (child instanceof Node) {
      node.appendChild(child);
    } else {
      node.appendChild(document.createTextNode(String(child)));
    }
  }
  return node;
}
