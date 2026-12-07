globalThis.__AIOPS_TEST_MODE__ = true;

function createMemoryStorage() {
  const map = new Map();
  return {
    get length() {
      return map.size;
    },
    clear() {
      map.clear();
    },
    getItem(key) {
      return map.has(String(key)) ? map.get(String(key)) : null;
    },
    key(index) {
      return Array.from(map.keys())[index] ?? null;
    },
    removeItem(key) {
      map.delete(String(key));
    },
    setItem(key, value) {
      map.set(String(key), String(value));
    },
  };
}

// Node 26 exposes an experimental localStorage getter that throws/is undefined without --localstorage-file
if (typeof globalThis.localStorage?.clear !== 'function') {
  const memLocal = createMemoryStorage();
  Object.defineProperty(globalThis, 'localStorage', { value: memLocal, configurable: true, writable: true });
  if (typeof window !== 'undefined') {
    Object.defineProperty(window, 'localStorage', { value: memLocal, configurable: true, writable: true });
  }
}
if (typeof globalThis.sessionStorage?.clear !== 'function') {
  const memSession = createMemoryStorage();
  Object.defineProperty(globalThis, 'sessionStorage', { value: memSession, configurable: true, writable: true });
  if (typeof window !== 'undefined') {
    Object.defineProperty(window, 'sessionStorage', { value: memSession, configurable: true, writable: true });
  }
}

// Polyfill requestAnimationFrame / URL.createObjectURL / dialog methods cleanly in jsdom
if (typeof globalThis.requestAnimationFrame !== 'function') {
  globalThis.requestAnimationFrame = (cb) => setTimeout(cb, 0);
}

if (typeof HTMLDialogElement !== 'undefined') {
  if (typeof HTMLDialogElement.prototype.showModal !== 'function') {
    HTMLDialogElement.prototype.showModal = function showModal() {
      this.setAttribute('open', '');
    };
  }
  if (typeof HTMLDialogElement.prototype.close !== 'function') {
    HTMLDialogElement.prototype.close = function close(returnValue = '') {
      this.returnValue = returnValue;
      this.removeAttribute('open');
      this.dispatchEvent(new Event('close'));
    };
  }
}

if (typeof URL.createObjectURL !== 'function') {
  URL.createObjectURL = () => 'blob:mock-download';
}
if (typeof URL.revokeObjectURL !== 'function') {
  URL.revokeObjectURL = () => {};
}

// Canvas stub so axe-core color-contrast doesn't crash on jsdom
if (typeof HTMLCanvasElement !== 'undefined') {
  HTMLCanvasElement.prototype.getContext = () => null;
}
