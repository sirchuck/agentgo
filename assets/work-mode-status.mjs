// AM-008/AM-009. The status card reads session usage and never initiates a model call.
const POPUP_ID = 'workModeStatusPopover';
const TRIGGER = '.work-mode-input-summary.work-mode-status-item';
const NUMBER = new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 });

function escapeHTML(value) {
  return String(value ?? '').replace(/[&<>"']/g, character => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
  })[character]);
}

function count(value) {
  const result = Number(value);
  return Number.isFinite(result) ? Math.max(0, Math.floor(result)) : 0;
}

function formatCount(value) { return NUMBER.format(count(value)); }

function formatBytes(value) {
  const bytes = count(value);
  if (bytes < 1024) return `${formatCount(bytes)} B`;
  const unit = bytes < 1048576 ? 1024 : 1048576;
  const amount = bytes / unit;
  return `${amount.toLocaleString(undefined, { maximumFractionDigits: 1 })} ${unit === 1024 ? 'KB' : 'MB'}`;
}

function formatTime(value) {
  const date = new Date(value);
  return Number.isFinite(date.getTime()) ? date.toLocaleString(undefined, {
    year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit'
  }) : 'Unavailable';
}

export function normalizeSessionUsage(value) {
  if (!value || value.ok !== true || typeof value.sessionId !== 'string') throw new Error('Session usage is unavailable.');
  const fields = ['requests', 'inputTokens', 'outputTokens', 'estimatedInputTokens', 'estimatedOutputTokens', 'unknownInputRequests', 'unknownOutputRequests'];
  for (const key of fields) {
    if (typeof value[key] !== 'number' || !Number.isFinite(value[key]) || value[key] < 0) throw new Error('Session usage is incomplete.');
  }
  return {
    ...value,
    ...Object.fromEntries(fields.map(key => [key, count(value[key])])),
    trackingNote: typeof value.trackingNote === 'string' ? value.trackingNote : '',
    startedAt: typeof value.startedAt === 'string' ? value.startedAt : '',
    updatedAt: typeof value.updatedAt === 'string' ? value.updatedAt : ''
  };
}

// Unknown requests make a subtotal incomplete. Zero usage remains a real zero.
export function sessionTokenDisplay(reportedValue, estimatedValue, unknownValue, estimatedRequests = 0) {
  const reported = count(reportedValue), estimated = count(estimatedValue), unknown = count(unknownValue);
  const known = reported + estimated;
  const approximate = estimated > 0 || count(estimatedRequests) > 0;
  const text = unknown && !known ? 'Unknown' : `${approximate ? '~' : ''}${formatCount(known)}${unknown ? '+' : ''}`;
  const detail = approximate
    ? `${formatCount(reported)} reported + ${formatCount(estimated)} estimated`
    : `${formatCount(reported)} provider-reported`;
  return { reported, estimated, unknown, known, text, detail };
}

// The card never flips below the bar. CSS anchors its bottom above the full bar.
export function statusPopupGeometry(bar, viewport, emergencyStop = null) {
  const margin = 8, gap = 38; // AM-009: 30 px higher than the original 8 px gap.
  const left = Number(viewport.left) || 0, top = Number(viewport.top) || 0;
  const width = Math.max(0, Math.min(740, Number(viewport.width) - margin * 2));
  const pageLeft = Math.max(left + margin, Math.min(bar.left, left + Number(viewport.width) - margin - width));
  const overlapsStop = emergencyStop && emergencyStop.right > pageLeft && emergencyStop.left < pageLeft + width;
  const safeTop = overlapsStop ? Math.max(top, emergencyStop.bottom) : top;
  return {
    width,
    left: pageLeft - bar.left,
    maxHeight: Math.max(0, bar.top - safeTop - margin - gap),
    gap
  };
}

function row(label, value, detail = '') {
  return `<div class="work-mode-status-detail"><div class="ai-response-meta-row"><span>${escapeHTML(label)}</span><strong>${escapeHTML(value)}</strong></div>${detail ? `<p class="work-mode-status-explanation">${escapeHTML(detail)}</p>` : ''}</div>`;
}

function section(title, content) {
  return `<section class="ai-response-meta-group"><h3 class="ai-response-meta-group-title">${escapeHTML(title)}</h3>${content}</section>`;
}

function tokenMetric(label, direction, reported, estimated, unknown, estimatedRequests) {
  const display = sessionTokenDisplay(reported, estimated, unknown, estimatedRequests);
  return `<div class="work-mode-status-token${display.unknown ? ' is-incomplete' : ''}" data-work-usage="${escapeHTML(direction)}"><div class="work-mode-status-token-label">${escapeHTML(label)} <span>${escapeHTML(direction)}</span></div><strong class="work-mode-status-token-value">${escapeHTML(display.text)}</strong><div class="work-mode-status-token-detail">${escapeHTML(display.detail)}</div>${display.unknown ? `<div class="work-mode-status-unknown">${formatCount(display.unknown)} request${display.unknown === 1 ? '' : 's'} with unknown ${escapeHTML(direction)} usage. Total is incomplete.</div>` : ''}</div>`;
}

function sessionSection(usage, error, loading) {
  if (!usage) {
    const message = error ? 'Session usage is temporarily unavailable. It will retry automatically.' : loading ? 'Loading session usage…' : 'Waiting for the active session…';
    return section('Session token usage', `<div class="work-mode-status-usage-empty" role="status">${escapeHTML(message)}</div><p class="ai-response-meta-note">Uploaded tokens are AI input. Downloaded tokens are AI output. Unsent draft estimates are separate.</p>`);
  }
  const metrics = `<div class="work-mode-status-token-grid">${tokenMetric('Uploaded tokens', 'input', usage.inputTokens, usage.estimatedInputTokens, usage.unknownInputRequests, usage.estimatedInputRequests)}${tokenMetric('Downloaded tokens', 'output', usage.outputTokens, usage.estimatedOutputTokens, usage.unknownOutputRequests, usage.estimatedOutputRequests)}</div>`;
  let requestDetail = '';
  if (typeof usage.builderRequests === 'number' && typeof usage.observerRequests === 'number') requestDetail = `${formatCount(usage.builderRequests)} Builder · ${formatCount(usage.observerRequests)} Observer`;
  const tracking = usage.trackingNote || 'Only requests recorded since tracking began are included. Earlier usage is unavailable.';
  const estimates = usage.textOnlyInputEstimates ? '<p class="ai-response-meta-note">Some input estimates cover text only. Media tokens may add to the total.</p>' : '';
  const stale = error ? '<p class="work-mode-status-unknown" role="status">Refresh unavailable. Showing the last retrieved totals.</p>' : '';
  return section('Session token usage', metrics + row('Requests recorded', formatCount(usage.requests), requestDetail) + row('Tracking since', formatTime(usage.startedAt)) + `<p class="ai-response-meta-note">${escapeHTML(tracking)} Totals include recorded Work Mode requests across models. Repeated context counts each time it is sent. Refresh preserves totals. Restart Session resets them.</p>` + estimates + stale);
}

export function renderStatusContent(state = {}, usage = null, options = {}) {
  const input = state.summary || {}, settings = state.settings || {};
  const files = count(input.selectedFiles) + count(input.temporaryFiles);
  const draftSummary = `<div class="work-mode-status-draft"><div><span>Draft size</span><strong>${escapeHTML(formatBytes(input.bytes))}</strong></div><div><span>Draft tokens</span><strong>~${formatCount(input.tokens)}</strong></div><div><span>Files</span><strong>${formatCount(files)}</strong></div></div>`;
  const breakdown = row('Prompt text', formatBytes(input.promptBytes))
    + row(`Project files (${formatCount(input.selectedFiles)})`, formatBytes(input.selectedBytes))
    + row(`Temporary attachments (${formatCount(input.temporaryFiles)})`, formatBytes(input.attachmentBytes))
    + row('Memory text', settings.useMemory ? formatBytes(input.memoryBytes) : 'Off');
  const draft = section('Current draft', draftSummary + breakdown + '<p class="ai-response-meta-note">These are unsent contents. Final instructions, context and provider tokenization can change the request size. Image tokens are approximate.</p>');
  const settingRows = row('Image compression', settings.autoCompressImages ? 'On' : 'Off', 'Controls compression of image attachments before sending.')
    + row('Response mode', settings.responseMode || 'Auto', settings.responseDescription || '')
    + row('AgentGO styling', settings.agentGOStyling ? 'On' : 'Off', 'Applies the configured response formatting when supported by the request mode.')
    + row('Role context', settings.includeRoleContext ? 'On' : 'Off', 'Includes configured role instructions in applicable requests.')
    + row('Work Mode memory', settings.useMemory ? 'On' : 'Off', 'Controls inclusion of saved Work Mode memory. Manage it from Memory on the status line.');
  const models = Array.isArray(state.models) ? state.models : [];
  let modelRows = row('Activity', state.activity || 'Ready') + row('Mode', state.agentic ? 'Agentic Mode' : 'Work Mode');
  models.forEach(model => {
    let limit = 'Managed by provider';
    if (model.limitUnknown) limit = 'Unavailable';
    else if (model.supported === false) limit = 'Not applicable';
    else if (model.mode === 'custom') limit = `${formatCount(model.saved)} tokens · Custom`;
    else if (count(model.effective)) limit = `${formatCount(model.effective)} tokens · Automatic`;
    modelRows += row(`${model.role || 'Current'} model`, model.label || model.id || 'Unavailable') + row(`${model.role || 'Model'} max output`, limit);
  });
  if (!models.length) modelRows += '<p class="ai-response-meta-note">Select a Builder model to see its output limit.</p>';
  if (count(input.potentialReturnTokens)) {
    modelRows += row('Full-file return estimate', `~${formatCount(input.potentialReturnTokens)} tokens`);
    const builder = models.find(model => model.role === 'Builder');
    if (builder && builder.mode === 'custom' && count(builder.saved) && count(input.potentialReturnTokens) > count(builder.saved)) modelRows += '<p class="work-mode-status-unknown">The full-file estimate exceeds the Builder’s custom output limit.</p>';
  }
  modelRows += `<p class="ai-response-meta-note">${state.agentic ? 'Agentic models are selected in Agentic settings. MaxOutput opens the existing Work Mode output settings.' : 'Use MaxOutput on the status line to change output limits.'} Agentic runs use their own concise request instructions.</p>`;
  return `<div class="ai-response-meta-grid">${draft}${sessionSection(usage, options.error, options.loading)}${section('Current settings', settingRows)}${section('Models and output limits', modelRows)}</div>`;
}

export function createWorkModeStatusPopup(bridge, environment = {}) {
  const doc = environment.document || document;
  const win = environment.window || window;
  const bar = doc.getElementById('workModePromptStatus');
  const overlay = doc.getElementById('workModeOverlay');
  if (!bar || !overlay || !bridge) return null;
  const popup = doc.createElement('div');
  popup.id = POPUP_ID;
  popup.className = 'ai-response-meta-popover work-mode-status-popover';
  popup.hidden = true;
  popup.setAttribute('role', 'dialog');
  popup.setAttribute('aria-label', 'Work Mode status and session token usage');
  popup.setAttribute('aria-live', 'off');
  popup.innerHTML = '<div class="ai-response-meta-head work-mode-status-head"><div><strong>Work Mode status</strong><div class="work-mode-status-pin-note" data-work-status-pin-note>Click the opening statistics to keep this open.</div></div><button class="work-mode-status-close" type="button" data-work-status-close aria-label="Close Work Mode status"><svg aria-hidden="true" viewBox="0 0 24 24" focusable="false"><path d="M6 6L18 18M18 6L6 18" /></svg></button></div><div class="work-mode-status-scroll" data-work-status-content></div>';
  const body = popup.querySelector('[data-work-status-content]');
  const pinNote = popup.querySelector('[data-work-status-pin-note]');
  let opened = false, pinned = false, hovered = false, suppressed = false, disposed = false;
  let hideTimer = 0, renderFrame = 0, inFlight = false, lastFetch = 0, nextPoll = 0;
  let usage = null, usageError = false, stateKey = '', priorActivity = '', lastHTML = '';
  const cleanups = [];

  const listen = (node, event, callback, options) => {
    node?.addEventListener(event, callback, options);
    cleanups.push(() => node?.removeEventListener(event, callback, options));
  };

  function readState() {
    try { return bridge.state?.() || {}; } catch (_) { return {}; }
  }

  function modeVisible() {
    return !!bridge.isOpen?.() && doc.visibilityState !== 'hidden';
  }

  function setAttributeIfChanged(node, key, value) {
    if (node.getAttribute(key) !== value) node.setAttribute(key, value);
  }

  function prepareBar() {
    if (popup.parentElement !== bar) bar.appendChild(popup);
    bar.closest('.work-mode-prompt-wrap')?.classList.toggle('has-status-popup', opened && modeVisible());
    const titled = [bar, ...bar.querySelectorAll('[title]')];
    titled.forEach(node => {
      if (!popup.contains(node) && node.hasAttribute('title')) {
        if (node.matches('button') && !node.hasAttribute('aria-label')) node.setAttribute('aria-label', node.getAttribute('title'));
        node.removeAttribute('title');
      }
    });
    const trigger = bar.querySelector(TRIGGER);
    if (trigger) {
      if (trigger.tagName !== 'BUTTON') {
        setAttributeIfChanged(trigger, 'role', 'button');
        setAttributeIfChanged(trigger, 'tabindex', '0');
      }
      setAttributeIfChanged(trigger, 'aria-label', 'Open and pin Work Mode status and session token usage');
      setAttributeIfChanged(trigger, 'aria-haspopup', 'dialog');
      setAttributeIfChanged(trigger, 'aria-controls', POPUP_ID);
      setAttributeIfChanged(trigger, 'aria-expanded', opened && modeVisible() ? 'true' : 'false');
    }
  }

  function position() {
    if (!opened || !modeVisible()) { popup.hidden = true; return; }
    const rect = bar.getBoundingClientRect();
    const view = win.visualViewport;
    const main = bar.closest('.work-mode-main')?.getBoundingClientRect();
    const viewportLeft = view?.offsetLeft || 0;
    const viewportRight = viewportLeft + (view?.width || win.innerWidth);
    const left = Math.max(viewportLeft, main?.left ?? viewportLeft);
    const right = Math.min(viewportRight, main?.right ?? viewportRight);
    const stop = doc.getElementById('stopBtn');
    const stopRect = stop?.getClientRects().length && win.getComputedStyle(stop).visibility !== 'hidden' ? stop.getBoundingClientRect() : null;
    // Keep the header and close control below the fixed Emergency Stop if they share horizontal space.
    const geometry = statusPopupGeometry(rect, {
      left,
      top: Math.max(view?.offsetTop || 0, main?.top || 0),
      width: Math.max(0, right - left)
    }, stopRect);
    popup.style.width = `${geometry.width}px`;
    popup.style.left = `${geometry.left}px`;
    popup.style.bottom = `calc(100% + ${geometry.gap}px)`;
    popup.style.maxHeight = `${geometry.maxHeight}px`;
    // A hidden/squeezed status bar cannot host a visible card. Preserve the pin.
    popup.hidden = !bar.getClientRects().length || geometry.maxHeight < 56 || geometry.width < 80;
  }

  function render(state) {
    if (!opened) { popup.hidden = true; prepareBar(); return; }
    state = state || readState();
    synchronizeState(state);
    prepareBar();
    const html = renderStatusContent(state, usage, { error: usageError, loading: inFlight });
    if (html !== lastHTML) {
      const top = body.scrollTop;
      body.innerHTML = html;
      body.scrollTop = top;
      lastHTML = html;
    }
    pinNote.textContent = pinned ? 'Pinned · Use × to close.' : 'Click the opening statistics to keep this open.';
    position();
  }

  function synchronizeState(state) {
    const key = String(bridge.sessionKey?.() || '');
    if (stateKey !== key) {
      stateKey = key;
      usage = null;
      usageError = false;
      nextPoll = 0;
    }
    if (!state) return;
    const activity = String(state.requestKey || (state.busy ? 'busy' : ''));
    if (priorActivity && activity !== priorActivity) nextPoll = 0;
    priorActivity = activity;
  }

  async function refreshUsage(force = false) {
    if (disposed || inFlight || !modeVisible() || bridge.canPoll?.() === false) return;
    const now = Date.now();
    if (now < nextPoll && !force) return;
    if (now - lastFetch < 500) return;
    const owner = String(bridge.sessionKey?.() || '');
    inFlight = true;
    lastFetch = now;
    render();
    try {
      const data = normalizeSessionUsage(await bridge.api('/api/work-mode/usage', { method: 'GET', timeoutMs: 5000, cache: 'no-store' }));
      if (disposed || owner !== String(bridge.sessionKey?.() || '')) return;
      usage = data;
      usageError = false;
      nextPoll = Date.now() + 5000;
    } catch (_) {
      if (disposed || owner !== String(bridge.sessionKey?.() || '')) return;
      usageError = true;
      nextPoll = Date.now() + 10000;
    } finally {
      inFlight = false;
      if (!disposed) render();
    }
  }

  function tick() {
    if (disposed) return;
    if (!modeVisible()) {
      popup.hidden = true;
      if (!pinned) opened = false;
      prepareBar();
      return;
    }
    const state = opened ? readState() : null;
    synchronizeState(state);
    if (opened) render(state);
    void refreshUsage();
  }

  function requestRender() {
    if (renderFrame || disposed) return;
    renderFrame = win.requestAnimationFrame(() => { renderFrame = 0; tick(); });
  }

  function open(pin = false) {
    if (!modeVisible() || (suppressed && !pin)) return;
    win.clearTimeout(hideTimer);
    if (pin) { pinned = true; suppressed = false; }
    opened = true;
    const state = readState();
    synchronizeState(state);
    render(state);
    void refreshUsage(true);
  }

  function close(explicit = false) {
    if (pinned && !explicit) return;
    win.clearTimeout(hideTimer);
    opened = false;
    pinned = false;
    popup.hidden = true;
    if (explicit) suppressed = true;
    prepareBar();
  }

  function scheduleClose() {
    win.clearTimeout(hideTimer);
    if (!pinned) hideTimer = win.setTimeout(() => {
      if (!hovered && !popup.matches(':hover')) close();
    }, 350); // AM-009: allow pointer travel across the larger popup gap.
  }

  // The summary is re-rendered while editing. Delegate from the stable footer,
  // but only react when the pointer actually enters/leaves the summary (or its children).
  // Other footer controls must not open or extend the popup.
  listen(bar, 'pointerover', event => {
    if (event.pointerType === 'touch') return;
    const trigger = event.target.closest?.(TRIGGER);
    if (!trigger || !bar.contains(trigger) || trigger.contains(event.relatedTarget)) return;
    hovered = true;
    open();
  });
  listen(bar, 'pointerout', event => {
    if (event.pointerType === 'touch') return;
    const trigger = event.target.closest?.(TRIGGER);
    if (!trigger || !bar.contains(trigger) || trigger.contains(event.relatedTarget)) return;
    hovered = false;
    if (popup.contains(event.relatedTarget)) return;
    suppressed = false;
    scheduleClose();
  });
  listen(popup, 'pointerenter', () => win.clearTimeout(hideTimer));
  listen(popup, 'pointerleave', event => {
    // Only the summary itself keeps hover open. Moving to other footer items
    // must not leave an unpinned card stranded on screen.
    if (bar.querySelector(TRIGGER)?.contains(event.relatedTarget)) { hovered = true; return; }
    hovered = false;
    suppressed = false;
    scheduleClose();
  });
  listen(bar, 'click', event => {
    const trigger = event.target.closest?.(TRIGGER);
    if (!trigger || !bar.contains(trigger)) return;
    event.preventDefault();
    open(true);
  });
  listen(bar, 'keydown', event => {
    const trigger = event.target.closest?.(TRIGGER);
    if (!trigger || trigger.tagName === 'BUTTON' || !['Enter', ' '].includes(event.key)) return;
    event.preventDefault();
    open(true);
  });
  listen(bar, 'focusin', event => {
    if (!popup.contains(event.target) && event.target.closest?.(TRIGGER)) open();
  });
  listen(bar, 'focusout', event => {
    if (bar.contains(event.relatedTarget)) return;
    suppressed = false;
    scheduleClose();
  });
  listen(popup.querySelector('[data-work-status-close]'), 'click', event => {
    event.preventDefault();
    event.stopPropagation();
    close(true);
    bar.querySelector(TRIGGER)?.focus({ preventScroll: true });
  });
  listen(doc, 'click', event => {
    if (opened && !pinned && !bar.contains(event.target)) close();
  });
  listen(doc, 'keydown', event => {
    if (event.key === 'Escape' && opened && !pinned) close(true);
  });
  listen(win, 'resize', position);
  listen(win.visualViewport, 'resize', position);
  listen(win.visualViewport, 'scroll', position);
  listen(doc, 'visibilitychange', () => { nextPoll = 0; tick(); });
  listen(doc, 'scroll', position, true);
  listen(doc.getElementById('workModePromptInput'), 'input', requestRender);

  const mutation = new win.MutationObserver(records => {
    if (records.every(record => popup === record.target || popup.contains(record.target))) return;
    prepareBar();
    requestRender();
  });
  mutation.observe(bar, { childList: true, subtree: true, attributes: true, attributeFilter: ['title'] });
  const visibility = new win.MutationObserver(() => { nextPoll = 0; tick(); });
  for (const id of ['workModeOverlay', 'chatModal', 'agentGOMonitorOverlay', 'agentGOMailOverlay']) {
    const element = doc.getElementById(id);
    if (element) visibility.observe(element, { attributes: true, attributeFilter: ['class'] });
  }
  const resize = win.ResizeObserver ? new win.ResizeObserver(position) : null;
  resize?.observe(bar);
  const timer = win.setInterval(tick, 1000);
  prepareBar();
  tick();

  return {
    refresh: () => { nextPoll = 0; tick(); },
    destroy: () => {
      disposed = true;
      win.clearInterval(timer);
      win.clearTimeout(hideTimer);
      win.cancelAnimationFrame(renderFrame);
      mutation.disconnect();
      visibility.disconnect();
      resize?.disconnect();
      cleanups.forEach(cleanup => cleanup());
      bar.closest('.work-mode-prompt-wrap')?.classList.remove('has-status-popup');
      popup.remove();
    }
  };
}

if (typeof window !== 'undefined' && window.agentGOWorkModeStatusBridge && !window.AgentGOWorkModeStatus) {
  window.AgentGOWorkModeStatus = createWorkModeStatusPopup(window.agentGOWorkModeStatusBridge);
}
