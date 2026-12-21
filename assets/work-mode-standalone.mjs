// AM-018: Read-only JSON / YAML / XML explorer for pasted and selected files.
// File parsing takes place locally in the browser. ProjectWork reads are GET only.
import {parseJSONDocument} from './work-mode-json-core.mjs?v=530';
import {parseXMLDocument, parseYAMLDocument, detectStructuredFormat} from './work-mode-structured-core.mjs?v=534';
import {mountStandalone, unmountStandalone} from './work-mode-json.mjs?v=534';

const MAX_BYTES = 5_000_000;
const SUPPORTED = /\.(json|ya?ml|xml)$/i;
const launcher = document.getElementById('workModeStructuredBtn');
const bridge = window.AgentGOStructuredExplorerBridge;
const enc = new TextEncoder();

function extensionFormat(name) {
  const ext = SUPPORTED.exec(String(name || ''))?.[1]?.toLowerCase();
  return ext === 'json' ? 'json' : ext === 'xml' ? 'xml' : (ext === 'yaml' || ext === 'yml') ? 'yaml' : '';
}

function formatAndParse(text, choice, filename = '') {
  const raw = String(text ?? '');
  if (!raw.trim()) throw new Error('Paste data or open a supported file first.');
  if (enc.encode(raw).length > MAX_BYTES) throw new Error('This file is over the 5 MB explorer limit. The original file has not been changed.');
  let format = choice === 'auto' ? extensionFormat(filename) : choice;
  if (!format) {
    try { return {format: 'json', parsed: parseJSONDocument(raw)}; } catch (_) {}
    format = detectStructuredFormat(raw);
  }
  if (!format) throw new Error('Format is unclear. Select JSON, XML or YAML from the format menu, then Explore.');
  if (format === 'json') return {format, parsed: parseJSONDocument(raw)};
  if (format === 'xml') return {format, parsed: parseXMLDocument(raw)};
  if (format === 'yaml') return {format, parsed: parseYAMLDocument(raw, {requireConfidence: choice === 'auto' && !extensionFormat(filename)})};
  throw new Error('Unsupported format.');
}

function makeDialog() {
  const overlay = document.createElement('div');
  overlay.id = 'workModeStructuredModal';
  overlay.className = 'wm-standalone-backdrop';
  overlay.hidden = true;
  overlay.innerHTML = `
    <section class="wm-standalone-dialog" role="dialog" aria-modal="true" aria-labelledby="wmStandaloneTitle" tabindex="-1">
      <header class="wm-standalone-head">
        <div><h2 id="wmStandaloneTitle">Structured Data Explorer</h2><p>JSON · YAML · XML &nbsp;·&nbsp; Read-only · No AI calls</p></div>
        <button type="button" class="wm-standalone-close" aria-label="Close Structured Data Explorer" title="Close">×</button>
      </header>
      <div class="wm-standalone-import">
        <div class="wm-standalone-drop" role="button" tabindex="0" aria-label="Choose a JSON YAML or XML file to open">
          <span class="wm-standalone-drop-icon" aria-hidden="true">⇪</span>
          <strong>Drop a JSON, YAML or XML file here</strong>
          <span>or <button type="button" class="wm-standalone-pick">Choose file</button> from your device</span>
          <span class="wm-standalone-note">Files stay in your browser. Nothing is saved or sent to AI.</span>
        </div>
        <input class="wm-standalone-file" type="file" accept=".json,.yaml,.yml,.xml,application/json,application/xml,text/xml,text/yaml" hidden aria-label="Open structured data file" />
        <label class="wm-standalone-paste-label" for="wmStandalonePaste">Or paste the data</label>
        <textarea class="wm-standalone-paste" id="wmStandalonePaste" spellcheck="false" rows="8" placeholder="Paste JSON, YAML or XML text…"></textarea>
        <div class="wm-standalone-import-actions">
          <label>Format <select class="wm-standalone-format" aria-label="Data format"><option value="auto">Auto detect</option><option value="json">JSON</option><option value="yaml">YAML</option><option value="xml">XML</option></select></label>
          <button class="wm-standalone-explore" type="button">Explore Data</button>
        </div>
        <p class="wm-standalone-status" role="status" aria-live="polite"></p>
      </div>
      <div class="wm-standalone-result" hidden>
        <div class="wm-standalone-result-head"><span class="wm-standalone-source"></span><button type="button" class="wm-standalone-another">Open another</button></div>
        <div class="work-mode-json-explorer wm-standalone-viewer"></div>
      </div>
    </section>`;
  document.body.append(overlay);
  return overlay;
}

if (launcher && bridge) {
  const overlay = makeDialog();
  const dialog = overlay.querySelector('.wm-standalone-dialog');
  const importPanel = overlay.querySelector('.wm-standalone-import');
  const resultPanel = overlay.querySelector('.wm-standalone-result');
  const viewer = overlay.querySelector('.wm-standalone-viewer');
  const sourceName = overlay.querySelector('.wm-standalone-source');
  const paste = overlay.querySelector('.wm-standalone-paste');
  const pick = overlay.querySelector('.wm-standalone-pick');
  const fileInput = overlay.querySelector('.wm-standalone-file');
  const drop = overlay.querySelector('.wm-standalone-drop');
  const select = overlay.querySelector('.wm-standalone-format');
  const status = overlay.querySelector('.wm-standalone-status');
  const exploreButton = overlay.querySelector('.wm-standalone-explore');
  const closeButton = overlay.querySelector('.wm-standalone-close');
  const anotherButton = overlay.querySelector('.wm-standalone-another');
  let stagedFilename = '';
  let busySerial = 0;
  let previouslyFocused = null;

  const displayStatus = (message, isError = false) => {
    status.textContent = message;
    status.classList.toggle('is-error', isError);
  };
  const clearExplorer = () => {
    unmountStandalone(viewer);
    resultPanel.hidden = true;
    importPanel.hidden = false;
    sourceName.textContent = '';
  };
  const resetImport = () => {
    clearExplorer();
    paste.value = '';
    fileInput.value = '';
    stagedFilename = '';
    select.value = 'auto';
    displayStatus('');
  };
  const openView = (raw, filename, format) => {
    const {format: detected, parsed} = formatAndParse(raw, format, filename);
    clearExplorer();
    sourceName.textContent = filename ? `Viewing ${filename} · ${detected.toUpperCase()}` : `Pasted data · ${detected.toUpperCase()}`;
    importPanel.hidden = true;
    resultPanel.hidden = false;
    mountStandalone(viewer, raw, detected, parsed);
    return detected;
  };
  const showError = err => {
    displayStatus(err?.message || 'Could not open the data.', true);
    importPanel.hidden = false;
    resultPanel.hidden = true;
  };
  const openFile = async file => {
    if (!file) return;
    if (!extensionFormat(file.name)) { showError(new Error('Choose a .json, .yaml, .yml, or .xml file.')); return; }
    const serial = ++busySerial;
    displayStatus('Opening file locally…');
    if (file.size > MAX_BYTES) { showError(new Error('The file exceeds the 5 MB explorer limit.')); return; }
    try {
      const text = await file.text();
      if (serial !== busySerial || overlay.hidden) return;
      stagedFilename = file.name;
      paste.value = text;
      select.value = 'auto';
      openView(text, file.name, 'auto');
    } catch (err) { if (serial === busySerial) showError(err); }
  };
  const close = () => {
    ++busySerial;
    overlay.hidden = true;
    resetImport();
    if (previouslyFocused?.isConnected) previouslyFocused.focus({preventScroll:true});
    previouslyFocused = null;
  };
  const open = async () => {
    if (!overlay.hidden) return;
    ++busySerial;
    previouslyFocused = document.activeElement;
    resetImport();
    overlay.hidden = false;
    dialog.focus({preventScroll:true});
    // Only one supported selection is unambiguous; never choose arbitrarily.
    const matches = (bridge.selected() || []).filter(p => extensionFormat(p));
    if (matches.length !== 1) { paste.focus({preventScroll:true}); return; }
    const path = matches[0];
    const serial = ++busySerial;
    try {
      displayStatus('Opening selected ProjectWork file…');
      const file = await bridge.read(path);
      if (serial !== busySerial || overlay.hidden) return;
      if (file.sizeBytes > MAX_BYTES) throw new Error('The selected ProjectWork file exceeds the 5 MB explorer limit.');
      stagedFilename = path.split('/').pop() || '';
      paste.value = String(file.content);
      select.value = 'auto';
      openView(file.content, stagedFilename, 'auto');
    } catch (err) { if (serial === busySerial) { showError(err); paste.focus({preventScroll:true}); } }
  };

  launcher.addEventListener('click', open);
  closeButton.addEventListener('click', close);
  anotherButton.addEventListener('click', () => { ++busySerial; resetImport(); paste.focus({preventScroll:true}); });
  overlay.addEventListener('pointerdown', e => { if (e.target === overlay) close(); });
  overlay.addEventListener('keydown', e => {
    if (e.key === 'Escape') {
      // Let the JSON explorer dismiss its breadcrumb menu first.
      if (viewer.querySelector('.wm-json-menu:not([hidden])')) return;
      e.preventDefault(); e.stopPropagation(); close();
    } else if (e.key === 'Tab') {
      const focusable = [...dialog.querySelectorAll('button:not([disabled]), input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex="0"]')].filter(el => !el.hidden && el.getClientRects().length);
      if (!focusable.length) return;
      if (e.shiftKey && document.activeElement === focusable[0]) { e.preventDefault(); focusable.at(-1).focus(); }
      if (!e.shiftKey && document.activeElement === focusable.at(-1)) { e.preventDefault(); focusable[0].focus(); }
    }
  });
  exploreButton.addEventListener('click', () => {
    try { openView(paste.value, stagedFilename, select.value); }
    catch (error) { showError(error); }
  });
  pick.addEventListener('click', e => { e.stopPropagation(); fileInput.click(); });
  fileInput.addEventListener('change', () => { const f = fileInput.files?.[0]; if (f) openFile(f); });
  drop.addEventListener('click', e => { if (!e.target.closest('.wm-standalone-pick')) fileInput.click(); });
  drop.addEventListener('keydown', e => { if (e.target === drop && (e.key === 'Enter' || e.key === ' ')) {e.preventDefault();fileInput.click();} });
  for (const eventName of ['dragenter','dragover']) drop.addEventListener(eventName, e => {
    e.preventDefault(); e.stopPropagation(); drop.classList.add('is-over');
  });
  for (const eventName of ['dragleave','drop']) drop.addEventListener(eventName, e => {
    e.preventDefault(); e.stopPropagation(); drop.classList.remove('is-over');
    if (eventName === 'drop') {
      const file = e.dataTransfer?.files?.[0];
      if (file) openFile(file);
    }
  });
}
