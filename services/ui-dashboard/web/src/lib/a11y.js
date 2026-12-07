/**
 * Accessibility primitives: centralized root ARIA live regions, focus management,
 * and native <dialog> / Popover progressive fallbacks.
 */

let politeTimer = null;

export function announcePolite(message, { coalesceMs = 0 } = {}) {
  const region = document.getElementById('a11y-announcer-polite');
  if (!region) return;
  const run = () => {
    region.textContent = '';
    // Force mutation observation for repeat announcements
    requestAnimationFrame(() => {
      region.textContent = String(message || '');
    });
  };
  if (coalesceMs > 0) {
    clearTimeout(politeTimer);
    politeTimer = setTimeout(run, coalesceMs);
  } else {
    run();
  }
}

export function announceAssertive(message) {
  const region = document.getElementById('a11y-announcer-assertive');
  if (!region) return;
  region.textContent = '';
  region.textContent = String(message || '');
}

export function focusPageHeading() {
  const heading = document.getElementById('page-heading');
  if (heading && typeof heading.focus === 'function') {
    heading.focus({ preventScroll: false });
  }
}

/**
 * Opens a native <dialog> via showModal() with clean jsdom fallback.
 */
export function safeShowModal(dialog) {
  if (!dialog) return;
  if (typeof dialog.showModal === 'function') {
    if (!dialog.open) {
      dialog.showModal();
    }
  } else {
    dialog.setAttribute('open', '');
  }
  const autoFocusEl = dialog.querySelector('[autofocus]');
  if (autoFocusEl && typeof autoFocusEl.focus === 'function') {
    autoFocusEl.focus();
  }
}

export function safeCloseDialog(dialog, returnValue = '') {
  if (!dialog) return;
  if (typeof dialog.close === 'function') {
    if (dialog.open) {
      dialog.close(returnValue);
    }
  } else {
    dialog.returnValue = returnValue;
    dialog.removeAttribute('open');
    dialog.dispatchEvent(new Event('close'));
  }
}

/**
 * Wires progressive fallback for <dialog closedby="any"> when browser lacks HTMLDialogElement.closedBy,
 * enforces returnValue reset on close, and handles dirty-form cancel guards.
 */
export function wireNativeDialog(dialog, { lightDismiss = false, isDirty = null, onClose = null } = {}) {
  if (!dialog) return;

  if (lightDismiss) {
    dialog.setAttribute('closedby', 'any');
    if (typeof HTMLDialogElement === 'undefined' || !('closedBy' in HTMLDialogElement.prototype)) {
      let pressedOutside = false;
      const isOutside = (e) => {
        const rect = dialog.getBoundingClientRect();
        if (rect.width === 0 && rect.height === 0) return false;
        return e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom;
      };
      dialog.addEventListener('pointerdown', (e) => {
        pressedOutside = isOutside(e);
      });
      dialog.addEventListener('pointerup', (e) => {
        if (pressedOutside && isOutside(e)) {
          safeCloseDialog(dialog, '');
        }
        pressedOutside = false;
      });
    }
  } else if (typeof isDirty === 'function') {
    dialog.setAttribute('closedby', 'none');
    dialog.addEventListener('cancel', (e) => {
      if (isDirty()) {
        e.preventDefault();
        announceAssertive('Unsaved changes present. Use Cancel or Submit inside the dialog.');
      }
    });
  }

  dialog.addEventListener('close', () => {
    const val = dialog.returnValue || '';
    dialog.returnValue = '';
    if (typeof onClose === 'function') {
      onClose(val);
    }
  });
}

/**
 * Progressive toggle helper for native [popover] elements (works in real browsers & jsdom).
 */
export function togglePopoverElement(popoverEl) {
  if (!popoverEl) return;
  if (typeof popoverEl.togglePopover === 'function') {
    popoverEl.togglePopover();
    return;
  }
  const isOpen = popoverEl.classList.contains(':popover-open');
  if (isOpen) {
    popoverEl.classList.remove(':popover-open');
    popoverEl.hidden = true;
  } else {
    popoverEl.hidden = false;
    popoverEl.classList.add(':popover-open');
  }
}

export function hidePopoverElement(popoverEl) {
  if (!popoverEl) return;
  if (typeof popoverEl.hidePopover === 'function') {
    try {
      popoverEl.hidePopover();
    } catch {
      // Already hidden
    }
    return;
  }
  popoverEl.classList.remove(':popover-open');
  popoverEl.hidden = true;
}
