const themeForm = document.querySelector('.theme-toggle-form');
const pageStrings = document.documentElement.dataset;
const recoveryKey = 'zipcodes_recovered';
const initialSelectValues = new WeakMap();
const idleSubmitContent = new WeakMap();
document.querySelectorAll('select').forEach((control) => {
  initialSelectValues.set(control, [...control.options].map((option) => option.selected));
});
let pageReloading = false;

function reloadOnce() {
  if (pageReloading) return;
  try {
    if (sessionStorage.getItem(recoveryKey) === 'true') return;
    sessionStorage.setItem(recoveryKey, 'true');
  } catch (_) {}
  pageReloading = true;
  window.location.reload();
}

function hasDirtyForm() {
  return [...document.forms].some((form) => [...form.elements].some((control) => {
    if (!control.name || ['hidden', 'button', 'submit', 'reset'].includes(control.type)) return false;
    if (control.type === 'checkbox' || control.type === 'radio') return control.checked !== control.defaultChecked;
    if (control instanceof HTMLSelectElement) {
      const initial = initialSelectValues.get(control);
      return initial ? [...control.options].some((option, index) => option.selected !== initial[index]) : false;
    }
    return control.value !== control.defaultValue;
  }));
}

function showBuildReloadPrompt() {
  const dock = document.getElementById('banner-dock');
  if (!dock || dock.querySelector('[data-update-banner]')) return;
  const banner = document.createElement('div');
  banner.className = 'site-banner site-banner-info update-banner';
  banner.setAttribute('data-update-banner', '');
  const label = document.createElement('span');
  label.className = 'site-banner-text';
  label.textContent = dock.dataset.updateAvailable || '';
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'btn btn-primary btn-sm';
  button.textContent = dock.dataset.updateReload || '';
  button.addEventListener('click', reloadOnce);
  banner.append(label, button);
  dock.appendChild(banner);
}

function observeBuildStamp(response) {
  const rendered = document.documentElement.dataset.build || '';
  const received = response.headers.get('X-Build') || '';
  if (!rendered || !received || rendered === received) return;
  if (hasDirtyForm()) {
    showBuildReloadPrompt();
    return;
  }
  window.setTimeout(reloadOnce, 0);
}

function postConsentForm(form) {
  return fetchWithVisitorFeedback(form.action, {
    method: 'POST',
    body: new FormData(form),
    credentials: 'same-origin',
    headers: { Accept: 'text/html' }
  });
}

const cookiePreferencesDialog = document.getElementById('cookie-preferences-modal');
if (cookiePreferencesDialog) {
  cookiePreferencesDialog.setAttribute('data-js-modal', '');
  if (cookiePreferencesDialog.open) cookiePreferencesDialog.close();

  document.querySelectorAll('[data-action="cookie-preferences"]').forEach((control) => {
    control.addEventListener('click', (event) => {
      event.preventDefault();
      if (typeof cookiePreferencesDialog.showModal === 'function') cookiePreferencesDialog.showModal();
    });
  });

  const form = cookiePreferencesDialog.querySelector('form[action$="/server/consent"]');
  if (form) {
    form.addEventListener('submit', (event) => {
      if (event.submitter?.formMethod === 'dialog') return;
      event.preventDefault();
      postConsentForm(form).then((response) => {
        if (!response.ok) { form.submit(); return; }
        window.location.reload();
      }).catch(() => form.submit());
    });
  }
}

const toastContainer = document.getElementById('toast-container');
const toastQueue = [];
const toastItems = new Map();
let nextToastID = 0;
const toastIcons = { success: '✓', info: 'ℹ', warning: '⚠', error: '✗' };

function toastDuration(type) {
  const value = type === 'warning' ? toastContainer?.dataset.toastWarningDuration : toastContainer?.dataset.toastDuration;
  const parsed = Number.parseInt(value, 10);
  return Number.isFinite(parsed) && parsed >= 0 ? parsed * 1000 : (type === 'warning' ? 5000 : 3000);
}

function dismissToast(id) {
  const item = toastItems.get(id);
  if (!item) return;
  window.clearTimeout(item.timer);
  const queuedIndex = toastQueue.indexOf(item);
  if (queuedIndex >= 0) {
    toastQueue.splice(queuedIndex, 1);
    toastItems.delete(id);
    return;
  }
  if (!item.node || item.removing) return;
  item.removing = true;
  item.node.classList.remove('toast-visible');
  item.node.classList.add('toast-removing');
  const remove = () => {
    if (item.removed) return;
    item.removed = true;
    item.node?.remove();
    toastItems.delete(id);
    showQueuedToasts();
  };
  item.node.addEventListener('transitionend', remove, { once: true });
  window.setTimeout(remove, 250);
}

function showQueuedToasts() {
  if (!toastContainer) return;
  while (toastQueue.length && toastContainer.children.length < 5) {
    const item = toastQueue.shift();
    if (!item || !toastItems.has(item.id)) continue;
    if (item.everShown) toastContainer.append(item.node);
    else toastContainer.prepend(item.node);
    item.everShown = true;
    window.requestAnimationFrame(() => item.node.classList.add('toast-visible'));
    if (item.duration > 0) startToastTimer(item);
  }
}

function startToastTimer(item) {
  item.startedAt = performance.now();
  item.timer = window.setTimeout(() => dismissToast(item.id), item.remaining);
}

function showToast(message, type = 'info') {
  if (!toastContainer || typeof message !== 'string' || !message.trim()) return null;
  const safeType = Object.prototype.hasOwnProperty.call(toastIcons, type) ? type : 'info';
  const id = `toast-${++nextToastID}`;
  const duration = safeType === 'error' ? 0 : toastDuration(safeType);
  const node = document.createElement('div');
  node.className = `toast toast-${safeType}`;
  node.dataset.toastId = id;
  node.setAttribute('role', safeType === 'error' || safeType === 'warning' ? 'alert' : 'status');
  node.setAttribute('aria-live', safeType === 'error' || safeType === 'warning' ? 'assertive' : 'polite');
  node.setAttribute('aria-atomic', 'true');

  const icon = document.createElement('span');
  icon.className = 'toast-icon';
  icon.setAttribute('aria-hidden', 'true');
  icon.textContent = toastIcons[safeType];
  const text = document.createElement('span');
  text.className = 'toast-message';
  text.textContent = message;
  const close = document.createElement('button');
  close.className = 'btn btn-icon toast-close';
  close.type = 'button';
  close.setAttribute('aria-label', toastContainer?.dataset.toastCloseLabel || '');
  close.textContent = '×';
  const progress = document.createElement('div');
  progress.className = 'toast-progress';
  progress.setAttribute('aria-hidden', 'true');
  node.append(icon, text, close);
  if (duration > 0) {
    node.append(progress);
  }

  const item = { id, node, duration, remaining: duration, timer: 0, removing: false, removed: false, everShown: false, paused: false };
  toastItems.set(id, item);
  toastQueue.push(item);
  showQueuedToasts();
  return id;
}

function dismissAllToasts() {
  toastItems.forEach((item) => dismissToast(item.id));
}

function showRateLimitToast() {
  return showToast(toastContainer?.dataset.toastRateLimited || '', 'warning');
}

window.showToast = showToast;
window.dismissToast = dismissToast;
window.dismissAllToasts = dismissAllToasts;
window.showRateLimitToast = showRateLimitToast;

async function fetchWithVisitorFeedback(input, init) {
  const response = await fetch(input, init);
  if (response.status === 429) window.showRateLimitToast();
  observeBuildStamp(response);
  return response;
}

window.fetchWithVisitorFeedback = fetchWithVisitorFeedback;

document.querySelectorAll('[data-visitor-flash]').forEach((flash) => {
  const id = showToast(flash.textContent.trim(), flash.dataset.type || 'info');
  if (id) flash.remove();
});

toastContainer?.addEventListener('click', (event) => {
  const toast = event.target.closest('.toast');
  if (!toast) return;
  const item = toastItems.get(toast.dataset.toastId);
  if (item) dismissToast(item.id);
});

document.addEventListener('keydown', (event) => {
  if (event.key !== 'Escape' || !toastContainer?.firstElementChild) return;
  const id = toastContainer.firstElementChild.dataset.toastId;
  if (id) dismissToast(id);
});

toastContainer?.addEventListener('mouseover', (event) => {
  const toast = event.target.closest('.toast');
  const item = toast && toastItems.get(toast.dataset.toastId);
  if (!item || item.duration === 0 || item.paused) return;
  window.clearTimeout(item.timer);
  item.timer = 0;
  item.remaining = Math.max(0, item.remaining - (performance.now() - item.startedAt));
  item.paused = true;
});

toastContainer?.addEventListener('mouseout', (event) => {
  const toast = event.target.closest('.toast');
  if (!toast || toast.contains(event.relatedTarget)) return;
  const item = toastItems.get(toast.dataset.toastId);
  if (!item || item.duration === 0 || !item.paused) return;
  item.paused = false;
  startToastTimer(item);
});

function publishOfflineVariant(registration) {
  const variant = document.querySelector('meta[name="offline-variant"]')?.content || '';
  if (!variant) return;
  const message = { type: 'OFFLINE_VARIANT', variant, url: location.href };
  navigator.serviceWorker.controller?.postMessage(message);
  registration?.active?.postMessage(message);
}

function publishNetworkStatus(registration) {
  const message = { type: 'NETWORK_STATUS', online: navigator.onLine };
  new Set([navigator.serviceWorker.controller, registration?.active]).forEach((worker) => worker?.postMessage(message));
}

if (themeForm) {
  const themeInput = themeForm.querySelector('input[name="theme"]');
  themeForm.addEventListener('submit', () => {
    if (!themeInput) return;
    const currentTheme = ['theme-light', 'theme-dark', 'theme-auto'].find((name) => document.documentElement.classList.contains(name))?.slice(6) || document.documentElement.dataset.theme || 'dark';
    themeInput.value = currentTheme === 'dark' ? 'light' : currentTheme === 'light' ? 'auto' : 'dark';
    document.documentElement.dataset.theme = themeInput.value;
    document.documentElement.classList.remove('theme-dark', 'theme-light', 'theme-auto');
    document.documentElement.classList.add(`theme-${themeInput.value}`);
  });
}

document.addEventListener('keydown', (event) => {
  if (event.key !== 'Tab') return;
  const dialog = [...document.querySelectorAll('dialog[open]')].find((element) => element.matches(':modal'));
  if (!dialog) return;
  const focusable = [...dialog.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])')]
    .filter((element) => element.getClientRects().length > 0 && element.getAttribute('aria-hidden') !== 'true');
  if (!focusable.length) {
    event.preventDefault();
    dialog.focus();
    return;
  }
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  if (event.shiftKey && (document.activeElement === first || !dialog.contains(document.activeElement))) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && (document.activeElement === last || !dialog.contains(document.activeElement))) {
    event.preventDefault();
    first.focus();
  }
});

document.addEventListener('submit', async (event) => {
  const form = event.target.closest('.site-banner-dismiss');
  if (!form) return;
  event.preventDefault();
  const id = form.elements.id?.value;
  if (!id) return form.submit();
  const params = new URLSearchParams(new FormData(form));
  try {
    const response = await fetchWithVisitorFeedback(form.action, {
      method: 'POST',
      body: params,
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' },
    });
    if (response.status === 429) {
      setSubmitFormBusy(form, false);
      return;
    }
    if (!response.ok) return form.submit();
    const match = document.cookie.match(/(?:^|;\s*)dismissed_announcements=([^;]*)/);
    const ids = match ? decodeURIComponent(match[1]).split(',').filter(Boolean) : [];
    if (!ids.includes(id)) ids.push(id);
    const secure = window.location.protocol === 'https:' ? '; Secure' : '';
    document.cookie = `dismissed_announcements=${encodeURIComponent(ids.join(','))}; path=/; max-age=31536000; SameSite=Lax${secure}`;
    form.closest('.site-banner')?.remove();
  } catch (_) {
    form.submit();
  }
});

document.addEventListener('click', async (event) => {
  const button = event.target.closest('[data-js-copy]');
  if (!button) return;
  const value = button.dataset.copy ?? button.closest('.copy-value')?.querySelector('code')?.textContent ?? '';
  try {
    await navigator.clipboard.writeText(value);
  } catch (_) {
    const field = document.createElement('textarea');
    field.value = value;
    field.setAttribute('readonly', '');
    field.className = 'visually-hidden';
    document.body.append(field);
    field.select();
    const copied = document.execCommand('copy');
    field.remove();
    if (!copied) return;
  }
  const label = button.dataset.copiedLabel || pageStrings.copyLabel || '';
  window.showToast(label, 'success');
  button.dataset.originalLabel ||= button.textContent;
  button.textContent = `✓ ${label}`;
  button.classList.add('is-copied');
  button.setAttribute('aria-live', 'polite');
  window.setTimeout(() => {
    button.textContent = button.dataset.originalLabel;
    button.classList.remove('is-copied');
  }, 2000);
});

const navCheckbox = document.querySelector('.nav-checkbox');

if (navCheckbox) {
  const drawer = document.querySelector('.nav-panel');
  const overlay = document.querySelector('.nav-overlay');
  const firstLink = drawer?.querySelector('a[href]');
  const syncDrawerState = () => {
    drawer?.toggleAttribute('inert', !navCheckbox.checked);
    overlay?.toggleAttribute('inert', !navCheckbox.checked);
  };
  syncDrawerState();
  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape' && navCheckbox.checked) {
      navCheckbox.checked = false;
      navCheckbox.focus();
    }
  });
  navCheckbox.addEventListener('change', () => {
    syncDrawerState();
    if (navCheckbox.checked) {
      firstLink?.focus();
    } else if (drawer?.contains(document.activeElement)) {
      navCheckbox.focus();
    }
  });
  drawer?.addEventListener('keydown', (event) => {
    if (event.key !== 'Tab') return;
    const links = [...drawer.querySelectorAll('a[href], button:not([disabled])')];
    if (!links.length) return;
    if (event.shiftKey && document.activeElement === links[0]) {
      event.preventDefault();
      links[links.length - 1].focus();
    } else if (!event.shiftKey && document.activeElement === links[links.length - 1]) {
      event.preventDefault();
      links[0].focus();
    }
  });
}

if ('serviceWorker' in navigator) {
  let bootFinished = false;
  let recoveryStarted = false;
  const recoveryKey = 'zipcodes_recovered';

  function showBootFailure() {
    const offline = navigator.onLine === false;
    const title = offline ? (pageStrings.offlineTitle || '') : (pageStrings.offlineUnavailableTitle || '');
    const heading = offline ? (pageStrings.offlineHeading || title) : (pageStrings.offlineUnavailableHeading || title);
    const message = offline ? (pageStrings.offlineMessage || '') : (pageStrings.offlineUnavailableMessage || '');
    const reload = pageStrings.offlineReload || '';
    document.title = title;
    document.body.replaceChildren();
    const colorScheme = document.querySelector('meta[name="color-scheme"]') || document.createElement('meta');
    colorScheme.name = 'color-scheme';
    colorScheme.content = 'dark light';
    if (!colorScheme.isConnected) document.head.append(colorScheme);
    const refresh = document.querySelector('meta[http-equiv="refresh"]') || document.createElement('meta');
    refresh.httpEquiv = 'refresh';
    refresh.content = '10';
    if (!refresh.isConnected) document.head.append(refresh);
    const main = document.createElement('main');
    const headingNode = document.createElement('h1');
    headingNode.textContent = heading;
    const messageNode = document.createElement('p');
    messageNode.textContent = message;
    const link = document.createElement('a');
    link.href = window.location.href;
    link.textContent = reload;
    main.append(headingNode, messageNode, link);
    document.body.append(main);
  }

  async function recoverServiceWorker() {
    if (recoveryStarted) return;
    recoveryStarted = true;
    let recovered = false;
    try {
      recovered = sessionStorage.getItem(recoveryKey) === 'true';
      if (!recovered) sessionStorage.setItem(recoveryKey, 'true');
    } catch (_) {
      recovered = true;
    }
    if (!recovered) {
      try {
        const registrations = await navigator.serviceWorker.getRegistrations();
        await Promise.race([Promise.all(registrations.map((registration) => registration.unregister())), new Promise((resolve) => window.setTimeout(resolve, 4500))]);
      } catch (_) {}
      try {
        await Promise.race([
          caches.keys().then((keys) => Promise.all(keys.map((key) => caches.delete(key)))),
          new Promise((resolve) => window.setTimeout(resolve, 4500)),
        ]);
      } catch (_) {}
      window.location.reload();
      return;
    }
    showBootFailure();
  }

  const bootWatchdog = window.setTimeout(() => {
    if (!bootFinished) recoverServiceWorker();
  }, 10000);

  let updateAccepted = false;

  function isInstalledApp() {
    return window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
  }

  function showUpdateNotification(registration) {
    if (!isInstalledApp()) {
      if (registration.waiting) {
        updateAccepted = true;
        registration.waiting.postMessage({ type: 'SKIP_WAITING' });
      }
      return;
    }
    const dock = document.getElementById('banner-dock');
    if (!dock || dock.querySelector('[data-update-banner]')) return;
    const banner = document.createElement('div');
    banner.className = 'site-banner site-banner-info update-banner';
    banner.setAttribute('data-update-banner', '');
    const label = document.createElement('span');
    label.className = 'site-banner-text';
    label.textContent = dock.dataset.updateAvailable || '';
    const updateButton = document.createElement('button');
    updateButton.type = 'button';
    updateButton.className = 'btn btn-primary btn-sm';
    updateButton.textContent = dock.dataset.updateNow || '';
    updateButton.addEventListener('click', updateApp);
    const laterButton = document.createElement('button');
    laterButton.type = 'button';
    laterButton.className = 'btn btn-secondary btn-sm';
    laterButton.textContent = dock.dataset.updateLater || '';
    laterButton.addEventListener('click', () => banner.remove());
    banner.append(label, updateButton, laterButton);
    dock.appendChild(banner);
  }

  function updateApp() {
    updateAccepted = true;
    navigator.serviceWorker.ready.then((registration) => {
      if (registration.waiting) {
        registration.waiting.postMessage({ type: 'SKIP_WAITING' });
        window.setTimeout(reloadOnce, 5000);
      } else {
        reloadOnce();
      }
    }).catch(() => reloadOnce());
  }

  navigator.serviceWorker.addEventListener('controllerchange', () => {
    if (updateAccepted) {
      reloadOnce();
    }
  });

  window.addEventListener('load', async () => {
    try {
      const workerURL = document.documentElement.dataset.worker || '/sw.js';
      const registration = await navigator.serviceWorker.register(workerURL);
      bootFinished = true;
      window.clearTimeout(bootWatchdog);
      publishOfflineVariant(registration);
      navigator.serviceWorker.ready.then(publishOfflineVariant).catch(() => {});
      publishNetworkStatus(registration);
      navigator.serviceWorker.ready.then(publishNetworkStatus).catch(() => {});
      window.addEventListener('online', () => publishNetworkStatus(registration));
      window.addEventListener('offline', () => publishNetworkStatus(registration));
      navigator.serviceWorker.addEventListener('controllerchange', () => publishNetworkStatus(registration));
      try {
        const offlineStrings = {
          lang: document.documentElement.lang || 'en',
          dir: document.documentElement.dir || 'ltr',
          title: pageStrings.offlineTitle || '',
          heading: pageStrings.offlineHeading || '',
          message: pageStrings.offlineMessage || '',
          unavailable_title: pageStrings.offlineUnavailableTitle || '',
          unavailable_heading: pageStrings.offlineUnavailableHeading || '',
          unavailable_message: pageStrings.offlineUnavailableMessage || '',
          reload: pageStrings.offlineReload || '',
        };
        const stringsCache = await caches.open('zipcodes-offline-strings');
        await stringsCache.put('/offline-strings.json', new Response(JSON.stringify(offlineStrings), { headers: { 'Content-Type': 'application/json' } }));
      } catch (_) {}
      if (registration.waiting) showUpdateNotification(registration);
      registration.addEventListener('updatefound', () => {
        const installing = registration.installing;
        if (!installing) return;
        installing.addEventListener('statechange', () => {
          if (installing.state === 'installed' && navigator.serviceWorker.controller) {
            showUpdateNotification(registration);
          }
        });
      });
    } catch (_) {
      bootFinished = true;
      window.clearTimeout(bootWatchdog);
      recoverServiceWorker();
    }
  });
}

function setSubmitFormBusy(form, busy) {
  Array.from(form.elements).filter((element) => element.type === 'submit').forEach((button) => {
    if (busy) {
      const isInput = button instanceof HTMLInputElement;
      if (isInput) button.dataset.idleValue ??= button.value;
      if (isInput && button.name) {
        button.dataset.idleName ??= button.name;
        const mirror = document.createElement('input');
        mirror.type = 'hidden';
        mirror.name = button.name;
        mirror.value = button.value;
        mirror.dataset.submitLoadingValue = '';
        form.append(mirror);
        button.removeAttribute('name');
      }
      else idleSubmitContent.set(button, Array.from(button.childNodes, (node) => node.cloneNode(true)));
      button.dataset.idleWidth ??= `${button.getBoundingClientRect().width}px`;
      button.style.minWidth = button.dataset.idleWidth;
      button.setAttribute('aria-busy', 'true');
      button.setAttribute('aria-disabled', 'true');
      button.classList.add('is-loading');
      if (button.dataset.loadingText) {
        if (isInput) button.value = button.dataset.loadingText;
        else {
          const label = document.createElement('span');
          label.className = 'submit-loading-text';
          label.textContent = button.dataset.loadingText;
          button.replaceChildren(label);
        }
      }
      return;
    }
    button.removeAttribute('aria-busy');
    button.removeAttribute('aria-disabled');
    button.classList.remove('is-loading');
    button.style.minWidth = '';
    if (button.dataset.idleName !== undefined) {
      button.name = button.dataset.idleName;
      delete button.dataset.idleName;
    }
    if (button instanceof HTMLInputElement && button.dataset.idleValue !== undefined) {
      button.value = button.dataset.idleValue;
      delete button.dataset.idleValue;
      delete button.dataset.idleWidth;
    } else if (idleSubmitContent.has(button)) {
      button.replaceChildren(...idleSubmitContent.get(button));
      idleSubmitContent.delete(button);
      delete button.dataset.idleWidth;
    }
  });
  if (!busy) form.querySelectorAll('input[data-submit-loading-value]').forEach((input) => input.remove());
  if (busy) form.dataset.submitting = 'true';
  else delete form.dataset.submitting;
}

document.addEventListener('submit', (event) => {
  const form = event.target;
  if (!(form instanceof HTMLFormElement) || form.method === 'dialog' || event.submitter?.formMethod === 'dialog') return;
  if (form.dataset.submitting) {
    event.preventDefault();
    return;
  }
  setSubmitFormBusy(form, true);
}, true);

window.addEventListener('pageshow', (event) => {
  if (!event.persisted) return;
  document.querySelectorAll('form[data-submitting]').forEach((form) => setSubmitFormBusy(form, false));
});

// Project feature: Health page auto-refresh
document.querySelectorAll('[data-js-health-refresh]').forEach((control) => {
  const template = control.querySelector('template');
  if (!template) return;
  const fragment = template.content.cloneNode(true);
  const countdown = fragment.querySelector('#countdown');
  const button = fragment.querySelector('button');
  if (!countdown || !button) return;

  control.setAttribute('role', 'group');
  control.setAttribute('aria-label', control.dataset.controlsLabel);

  const storageKey = 'zipcodes_health_refresh_paused';
  const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
  let paused = reducedMotion.matches;
  try {
    paused = paused || sessionStorage.getItem(storageKey) === 'true';
  } catch (_) {}

  let seconds = 30;
  let timer;
  const updateControl = () => {
    button.textContent = paused ? control.dataset.resumeLabel : control.dataset.pauseLabel;
    button.setAttribute('aria-pressed', String(paused));
    countdown.textContent = String(seconds);
    if (paused) {
      window.clearInterval(timer);
      timer = undefined;
      return;
    }
    if (timer) return;
    timer = window.setInterval(() => {
      seconds -= 1;
      countdown.textContent = String(seconds);
      if (seconds <= 0) window.location.reload();
    }, 1000);
  };

  button.addEventListener('click', () => {
    paused = !paused;
    seconds = 30;
    try {
      sessionStorage.setItem(storageKey, String(paused));
    } catch (_) {}
    updateControl();
  });
  reducedMotion.addEventListener?.('change', (event) => {
    if (!event.matches) return;
    paused = true;
    try {
      sessionStorage.setItem(storageKey, 'true');
    } catch (_) {}
    updateControl();
  });

  template.replaceWith(fragment);
  updateControl();
});
// End project feature: Health page auto-refresh
