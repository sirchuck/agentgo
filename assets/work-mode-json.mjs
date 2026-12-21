import {
  parseJSONDocument, formatJSONPath, nodeSource, validateRootName, createJSONSearch,
} from './work-mode-json-core.mjs?v=530';
import {
  detectStructuredFormat, parseXMLDocument, parseYAMLDocument,
  structuredPath, structuredNodeLabel, structuredNodeSource, structuredSearch, isStructureNode,
} from './work-mode-structured-core.mjs?v=534';

const ROW_HEIGHT = 28;
const MENU_PAGE_SIZE = 50;
const SEARCH_LIMIT = 2000;
const entries = new WeakMap();
const mounted = new Map();
let parseQueue = Promise.resolve();

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function button(label, action, className = '') {
  const node = element('button', `wm-json-button ${className}`.trim(), label);
  node.type = 'button';
  node.dataset.jsonAction = action;
  return node;
}

function isContainer(node) {
  return isStructureNode(node);
}

function explorerPath(doc, id, rootName) {
  return doc.format === 'json' ? formatJSONPath(doc, id, rootName) : structuredPath(doc, id, rootName);
}
function explorerSource(doc, id) {
  return doc.format === 'json' ? nodeSource(doc, id) : structuredNodeSource(doc, id);
}
function explorerLabel(doc, id) {
  return doc.format === 'json' ? nodeLabel(doc.nodes[id]) : structuredNodeLabel(doc, id);
}
function previewValue(doc, id) {
  const node = doc.nodes[id];
  if (node.type === 'object') return `{${node.children.length} field${node.children.length === 1 ? '' : 's'}}`;
  if (node.type === 'array') return `[${node.children.length} item${node.children.length === 1 ? '' : 's'}]`;
  if (node.type === 'document') return `${node.children.length} node${node.children.length === 1 ? '' : 's'}`;
  if (node.type === 'element' && node.children.length) return `<${node.name}> · ${node.children.length} ${node.children.length === 1 ? 'child' : 'children'}`;
  const value = node.type === 'element' ? node.value : node.value;
  const text = value === null ? 'null' : typeof value === 'string' ? value : String(value);
  const singleLine = text.replace(/\r?\n/g, ' ↵ ');
  const clipped = singleLine.length > 20 ? `${singleLine.slice(0, 20)}…` : singleLine;
  return node.type === 'string' ? `"${clipped}"` : clipped;
}

function shortText(value, length = 220) {
  const text = String(value);
  return text.length <= length ? text : `${text.slice(0, length)}…`;
}

function description(node) {
  if (isContainer(node)) {
    const count = node.children.length;
    const word = node.type === 'array' ? 'item' : (node.type === 'element' || node.type === 'document' ? 'child' : 'field');
    return `${count.toLocaleString()} ${word === 'child' && count !== 1 ? 'children' : word + (count === 1 ? '' : 's')}`;
  }
  return node.type;
}

function nodeLabel(node) {
  if (node.parentId === null) return 'Root';
  return typeof node.key === 'number' ? `[${node.key}]` : (node.key === '' ? '""' : node.key);
}

function initialState() {
  return {
    mode: 'pretty', selectedId: 0, expanded: new Set([0]),
    rootName: 'data', rootDraft: 'data', query: '', searchResult: null,
    searchIndex: -1, treeScroll: 0, rawScroll: 0, rawScrollLeft: 0,
    treeScrollLeft: 0, inspectorOpen: false,
  };
}

function parseLargeDocument(raw, format = 'json') {
  if (format === 'xml') return Promise.resolve().then(() => parseXMLDocument(raw));
  if (format === 'yaml') return Promise.resolve().then(() => parseYAMLDocument(raw));
  if (raw.length < 1000000 || typeof Worker !== 'function') {
    return Promise.resolve().then(() => parseJSONDocument(raw));
  }
  return new Promise((resolve, reject) => {
    let worker;
    try {
      worker = new Worker(new URL('./work-mode-json-worker.mjs?v=530', import.meta.url), { type: 'module' });
    } catch (_) {
      // Some local WebViews reject worker construction before an error event.
      try { resolve(parseJSONDocument(raw)); } catch (error) { reject(error); }
      return;
    }
    worker.onmessage = ({ data }) => {
      worker.terminate();
      if (data.error) reject(new SyntaxError(data.error));
      else resolve(data.document);
    };
    worker.onerror = () => {
      worker.terminate();
      // A restrictive local browser may prohibit workers. The same parser is
      // available on the main thread, and the original raw reply remains visible.
      try { resolve(parseJSONDocument(raw)); } catch (error) { reject(error); }
    };
    try {
      worker.postMessage({ raw });
    } catch (_) {
      worker.terminate();
      try { resolve(parseJSONDocument(raw)); } catch (error) { reject(error); }
    }
  });
}

function documentFor(entry) {
  if (entry.document) return Promise.resolve(entry.document);
  if (!entry.pending) {
    // Avoid starting a worker for every older message at the same instant.
    entry.pending = parseQueue.then(() => new Promise(resolve => setTimeout(resolve, 0)))
      .then(() => parseLargeDocument(entry.raw, entry.format))
      .then(doc => { entry.document = doc; return doc; });
    parseQueue = entry.pending.catch(() => {});
  }
  return entry.pending;
}

async function copyText(text) {
  try {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      await navigator.clipboard.writeText(text);
      return;
    }
  } catch (_) { /* Local HTTP sessions may need the selection fallback. */ }
  const previous = document.activeElement;
  const selection = window.getSelection();
  const ranges = [];
  if (selection) for (let i = 0; i < selection.rangeCount; i += 1) ranges.push(selection.getRangeAt(i).cloneRange());
  const field = element('textarea', 'wm-json-copy-buffer');
  field.value = text;
  field.setAttribute('aria-label', 'JSON clipboard buffer');
  document.body.append(field);
  field.focus({ preventScroll: true });
  field.select();
  let copied = false;
  try { copied = typeof document.execCommand === 'function' && document.execCommand('copy'); }
  finally {
    field.remove();
    if (previous && typeof previous.focus === 'function') previous.focus({ preventScroll: true });
    if (selection) {
      selection.removeAllRanges();
      ranges.forEach(range => selection.addRange(range));
    }
  }
  if (!copied) throw new Error('Clipboard access was denied. Select the text in Raw view and copy it manually.');
}

class JSONExplorer {
  constructor(host, entry) {
    this.host = host;
    this.entry = entry;
    this.state = entry.state;
    this.doc = null;
    this.format = entry.format || 'json';
    this.disposed = false;
    this.listeners = [];
    this.rows = [];
    this.rowIndices = new Map();
    this.matches = new Set();
    this.previewId = null;
    this.menu = null;
    this.searchSerial = 0;
    this.build();
    documentFor(entry).then(doc => {
      if (this.disposed) return;
      this.doc = doc;
      this.host.classList.remove('is-loading');
      this.host.removeAttribute('aria-busy');
      doc.format ||= this.format;
      this.meta.textContent = `${doc.nodes.length.toLocaleString()} value${doc.nodes.length === 1 ? '' : 's'}`;
      this.host.classList.toggle('is-xml', this.format === 'xml');
      this.host.classList.toggle('is-yaml', this.format === 'yaml');
      this.copyValueButton.disabled = false;
      this.rootInput.disabled = false;
      this.searchInput.disabled = false;
      this.prettyButton.disabled = false;
      this.updatePath();
      this.refreshRows();
      this.setMode(this.state.mode, false);
      this.updateInspector();
      if (this.state.searchResult) {
        this.matches = new Set(this.state.searchResult.ids);
        this.updateSearchCount();
        this.renderRows();
      } else if (this.state.query) this.runSearch(false);
      this.announce('');
    }).catch(error => {
      if (this.disposed) return;
      this.host.classList.remove('is-loading');
      this.host.removeAttribute('aria-busy');
      this.setMode('raw', false);
      this.announce(`Explorer unavailable; the complete raw JSON is shown. ${error.message}`, true);
    });
  }

  on(node, event, handler, options) {
    node.addEventListener(event, handler, options);
    this.listeners.push(() => node.removeEventListener(event, handler, options));
  }

  build() {
    this.host.classList.add('is-loading');
    this.host.setAttribute('aria-busy', 'true');
    // This markup is static. All provider content goes through textContent.
    this.host.innerHTML = `
      <div class="wm-json-toolbar">
        <div class="wm-json-heading"><strong>${this.format.toUpperCase()}</strong><span class="wm-json-meta">Opening explorer…</span></div>
        <div class="wm-json-view-switch" role="group" aria-label="JSON view"></div>
        <div class="wm-json-actions"></div>
      </div>
      <div class="wm-json-navigation">
        <div class="wm-json-path-heading"><div class="wm-json-current-heading"><span>Selected path</span><span class="wm-json-selected-preview" data-json-selected-preview></span></div><label>Root variable <input class="wm-json-root-input" data-json-root-name maxlength="80" spellcheck="false" autocomplete="off" aria-label="Root variable name"></label></div>
        <div class="wm-json-crumbs" aria-label="JSON breadcrumb navigation"></div>
        <code class="wm-json-path" data-json-selected-path></code>
        <div class="wm-json-hover" data-json-hover-path>Hover to preview a path · click a row to select it</div>
        <div class="wm-json-root-error" role="status" hidden>Use a JavaScript variable name, such as data or myvar.</div>
        <div class="wm-json-menu" role="dialog" aria-label="Choose a JSON field" hidden></div>
      </div>
      <div class="wm-json-search-bar">
        <input class="wm-json-search" data-json-search type="search" placeholder="Search keys, values, or paths" aria-label="Search structured data keys, values, or paths" autocomplete="off" spellcheck="false">
        <span class="wm-json-search-count" aria-live="polite"></span>
        <button type="button" class="wm-json-button wm-json-icon-button" data-json-action="previous-match" aria-label="Previous match" title="Previous match (Shift+Enter)">↑</button>
        <button type="button" class="wm-json-button wm-json-icon-button" data-json-action="next-match" aria-label="Next match" title="Next match (Enter)">↓</button>
      </div>
      <div class="wm-json-tree" data-json-tree role="tree" aria-label="Structured data values" tabindex="0"><div class="wm-json-tree-canvas"><div class="wm-json-tree-rows"></div></div></div>
      <pre class="wm-json-raw" data-json-raw tabindex="0" aria-label="Original raw response" hidden></pre>
      <details class="wm-json-inspector"><summary>Selected value</summary><pre tabindex="0" aria-label="Selected field value"></pre></details>
      <div class="wm-json-note" hidden></div>
      <div class="wm-json-feedback" role="status" aria-live="polite"></div>`;

    const find = selector => this.host.querySelector(selector);
    this.meta = find('.wm-json-meta');
    this.prettyButton = button('Pretty', 'pretty');
    this.rawButton = button('Raw', 'raw');
    find('.wm-json-view-switch').append(this.prettyButton, this.rawButton);
    this.copyJSONButton = button(this.format === 'json' ? 'Copy JSON' : 'Copy Original', 'copy-json');
    this.copyPathButton = button('Copy Path', 'copy-path');
    this.copyValueButton = button('Copy Value', 'copy-value');
    this.copyJSONButton.title = this.entry.standalone ? 'Copy the complete, unchanged imported data' : 'Copy the complete, unchanged original response';
    this.copyPathButton.title = this.format === 'xml' ? 'Copy the selected XPath expression' : 'Copy the selected path as a JavaScript expression';
    this.copyValueButton.title = this.format === 'json' ? 'Copy the selected value as JSON, including quotes around strings' : 'Copy the selected node or scalar';
    find('.wm-json-actions').append(this.copyJSONButton, this.copyPathButton, this.copyValueButton);
    this.rootInput = find('[data-json-root-name]');
    this.rootInput.value = this.state.rootDraft;
    this.path = find('[data-json-selected-path]');
    this.selectedPreview = find('[data-json-selected-preview]');
    this.hoverPath = find('[data-json-hover-path]');
    this.crumbs = find('.wm-json-crumbs');
    this.menuElement = find('.wm-json-menu');
    this.rootError = find('.wm-json-root-error');
    this.searchInput = find('[data-json-search]');
    this.searchInput.value = this.state.query;
    this.searchCount = find('.wm-json-search-count');
    this.previousMatch = find('[data-json-action="previous-match"]');
    this.nextMatch = find('[data-json-action="next-match"]');
    this.tree = find('[data-json-tree]');
    this.canvas = find('.wm-json-tree-canvas');
    this.rowLayer = find('.wm-json-tree-rows');
    this.raw = find('[data-json-raw]');
    this.raw.textContent = this.entry.raw;
    if (this.entry.standalone) this.raw.setAttribute('aria-label', 'Original raw data');
    this.inspector = find('.wm-json-inspector');
    this.inspector.open = this.state.inspectorOpen;
    this.note = find('.wm-json-note');
    this.feedback = find('.wm-json-feedback');
    [this.copyPathButton, this.copyValueButton, this.rootInput, this.searchInput, this.prettyButton, this.previousMatch, this.nextMatch].forEach(item => { item.disabled = true; });
    this.tree.hidden = true;
    this.raw.hidden = false;
    this.rawButton.setAttribute('aria-pressed', 'true');
    this.prettyButton.setAttribute('aria-pressed', 'false');

    this.on(this.host, 'click', event => this.handleClick(event));
    this.on(this.rootInput, 'input', () => {
      if (this.format === 'xml') return;
      this.state.rootDraft = this.rootInput.value;
      const valid = validateRootName(this.rootInput.value);
      if (valid) this.state.rootName = this.rootInput.value;
      this.updatePath();
      if (valid && this.state.query) this.scheduleSearch(false);
    });
    this.on(this.searchInput, 'input', () => {
      this.state.query = this.searchInput.value;
      this.scheduleSearch(true);
    });
    this.on(this.searchInput, 'keydown', event => {
      if (event.key === 'Enter') {
        event.preventDefault();
        if (this.state.searchResult) this.moveMatch(event.shiftKey ? -1 : 1);
        else this.runSearch(true);
      }
      if (event.key === 'Escape' && this.searchInput.value) {
        this.searchInput.value = this.state.query = '';
        this.runSearch(false);
        event.stopPropagation();
      }
    });
    this.on(this.tree, 'scroll', () => {
      if (this.tree.hidden) return;
      this.state.treeScroll = this.tree.scrollTop;
      this.state.treeScrollLeft = this.tree.scrollLeft;
      this.renderRows();
    }, { passive: true });
    this.on(this.raw, 'scroll', () => {
      if (this.raw.hidden) return;
      this.state.rawScroll = this.raw.scrollTop;
      this.state.rawScrollLeft = this.raw.scrollLeft;
    }, { passive: true });
    this.on(this.rowLayer, 'pointerover', event => {
      const row = event.target.closest('[data-json-node]');
      if (row) this.previewPath(Number(row.dataset.jsonNode));
    });
    this.on(this.tree, 'pointerleave', () => this.previewPath(null));
    this.on(this.tree, 'keydown', event => this.handleTreeKey(event));
    this.on(this.inspector, 'toggle', () => {
      this.state.inspectorOpen = this.inspector.open;
      this.updateInspector();
    });
    this.on(this.host, 'keydown', event => {
      if (event.key === 'Escape' && this.menu) {
        event.preventDefault();
        event.stopPropagation();
        this.closeMenu(true);
      }
    });
    this.on(document, 'pointerdown', event => {
      if (this.menu && !this.menuElement.contains(event.target) && !this.crumbs.contains(event.target)) this.closeMenu();
    });
    if (typeof ResizeObserver === 'function') {
      this.resizeObserver = new ResizeObserver(() => this.renderRows());
      this.resizeObserver.observe(this.tree);
    }
  }

  handleClick(event) {
    const target = event.target.closest('[data-json-action]');
    if (target && this.host.contains(target) && !target.disabled) {
      const action = target.dataset.jsonAction;
      if (action === 'pretty' || action === 'raw') this.setMode(action);
      else if (action.startsWith('copy-')) this.copy(action);
      else if (action === 'previous-match') this.moveMatch(-1);
      else if (action === 'next-match') this.moveMatch(1);
      else if (action === 'crumb') {
        const id = Number(target.dataset.jsonId);
        this.select(id, { reveal: false });
        if (isContainer(this.doc.nodes[id])) this.openMenu(id);
        else this.closeMenu();
      } else if (action === 'ancestors') {
        this.openMenu(this.state.selectedId, this.hiddenAncestors);
      } else if (action === 'menu-node') {
        const id = Number(target.dataset.jsonId);
        this.closeMenu();
        this.select(id, { expand: true });
        // A container immediately offers its next level, making the horizontal
        // trail useful even when the user never expands the vertical tree.
        if (isContainer(this.doc.nodes[id]) && this.doc.nodes[id].children.length) this.openMenu(id);
      } else if (action === 'menu-back' || action === 'menu-next') {
        this.menu.page += action === 'menu-next' ? 1 : -1;
        this.renderMenuItems();
      } else if (action === 'menu-close') this.closeMenu(true);
      return;
    }
    const row = event.target.closest('[data-json-node]');
    if (row && this.tree.contains(row)) {
      const id = Number(row.dataset.jsonNode);
      const toggle = event.target.closest('[data-json-toggle]');
      this.select(id, { reveal: false, focus: true });
      if (toggle) this.toggle(id);
    }
  }

  setMode(mode, save = true) {
    if (mode === 'pretty' && !this.doc) return;
    if (this.modeInitialized) this.captureScroll();
    if (save) this.state.mode = mode;
    this.tree.hidden = mode !== 'pretty';
    this.raw.hidden = mode !== 'raw';
    this.prettyButton.setAttribute('aria-pressed', String(mode === 'pretty'));
    this.rawButton.setAttribute('aria-pressed', String(mode === 'raw'));
    if (mode === 'raw') {
      this.raw.scrollTop = this.state.rawScroll;
      this.raw.scrollLeft = this.state.rawScrollLeft;
    } else {
      this.tree.scrollTop = this.state.treeScroll;
      this.tree.scrollLeft = this.state.treeScrollLeft;
      this.renderRows();
    }
    this.modeInitialized = true;
    this.closeMenu();
  }

  captureScroll() {
    // A hidden pane can report zero offsets even though it had been scrolled.
    // Keep the inactive pane's remembered position through feed redraws.
    if (!this.tree.hidden) {
      this.state.treeScroll = this.tree.scrollTop;
      this.state.treeScrollLeft = this.tree.scrollLeft;
    }
    if (!this.raw.hidden) {
      this.state.rawScroll = this.raw.scrollTop;
      this.state.rawScrollLeft = this.raw.scrollLeft;
    }
  }

  refreshRows() {
    if (!this.doc) return;
    const rows = [];
    const stack = [{ id: this.doc.rootId, close: false }];
    while (stack.length) {
      const item = stack.pop();
      rows.push(item);
      const node = this.doc.nodes[item.id];
      if (!item.close && node.children.length && this.state.expanded.has(node.id)) {
        if (this.format !== 'yaml' && node.type !== 'document') stack.push({ id: node.id, close: true });
        for (let i = node.children.length - 1; i >= 0; i -= 1) stack.push({ id: node.children[i], close: false });
      }
    }
    this.rows = rows;
    this.rowIndices = new Map();
    rows.forEach((row, index) => { if (!row.close) this.rowIndices.set(row.id, index); });
    this.canvas.style.height = `${rows.length * ROW_HEIGHT}px`;
    this.tree.style.height = `${Math.min(360, Math.max(112, rows.length * ROW_HEIGHT))}px`;
    if (!this.tree.hidden) this.tree.scrollTop = this.state.treeScroll;
    this.renderRows();
  }

  renderRows() {
    if (!this.doc || this.disposed || this.tree.hidden) return;
    const height = this.tree.clientHeight || Math.min(360, Math.max(112, this.rows.length * ROW_HEIGHT));
    const start = Math.max(0, Math.floor(this.tree.scrollTop / ROW_HEIGHT) - 7);
    const end = Math.min(this.rows.length, start + Math.ceil(height / ROW_HEIGHT) + 15);
    const focused = document.activeElement;
    const restoreFocus = focused && this.rowLayer.contains(focused) ? Number(focused.dataset.jsonNode) : null;
    const fragment = document.createDocumentFragment();
    for (let i = start; i < end; i += 1) fragment.append(this.renderRow(this.rows[i]));
    this.rowLayer.replaceChildren(fragment);
    this.rowLayer.style.transform = `translateY(${start * ROW_HEIGHT}px)`;
    this.tree.tabIndex = this.rowLayer.querySelector('[tabindex="0"]') ? -1 : 0;
    if (restoreFocus !== null) this.focusRow(restoreFocus);
  }

  renderRow(item) {
    const node = this.doc.nodes[item.id];
    const row = element('div', 'wm-json-row');
    row.style.paddingLeft = `${10 + Math.min(node.depth, 32) * 16}px`;
    const parent = node.parentId === null ? null : this.doc.nodes[node.parentId];
    const comma = parent && parent.children[parent.children.length - 1] !== node.id ? ',' : '';
    if (item.close) {
      row.classList.add('wm-json-closing');
      row.setAttribute('aria-hidden', 'true');
      const closeText = this.format === 'xml' ? `</${node.name}>` : `${node.type === 'array' ? ']' : '}'}${comma}`;
      row.append(element('span', 'wm-json-toggle-space'), element('span', '', closeText));
      return row;
    }
    row.dataset.jsonNode = node.id;
    row.setAttribute('role', 'treeitem');
    row.setAttribute('aria-level', node.depth + 1);
    row.setAttribute('aria-selected', String(this.state.selectedId === node.id));
    row.tabIndex = this.state.selectedId === node.id ? 0 : -1;
    row.classList.toggle('is-match', this.matches.has(node.id));
    if (node.children.length) {
      const open = this.state.expanded.has(node.id);
      row.setAttribute('aria-expanded', String(open));
      const toggle = element('button', 'wm-json-toggle', open ? '▾' : '▸');
      toggle.type = 'button';
      toggle.tabIndex = -1;
      toggle.dataset.jsonToggle = '';
      toggle.setAttribute('aria-label', `${open ? 'Collapse' : 'Expand'} ${shortText(explorerLabel(this.doc, node.id), 70)}`);
      row.append(toggle);
    } else row.append(element('span', 'wm-json-toggle-space'));
    if (this.format !== 'json') {
      this.renderStructuredRowContent(row, node);
      return row;
    }
    if (node.parentId !== null) {
      const label = typeof node.key === 'number' ? `[${node.key}] ` : `${JSON.stringify(node.key)}: `;
      row.append(element('span', typeof node.key === 'number' ? 'wm-json-array-key' : 'wm-json-key', shortText(label)));
    }
    if (isContainer(node)) {
      const opening = node.type === 'array' ? '[' : '{';
      const closing = node.type === 'array' ? ']' : '}';
      const open = node.children.length && this.state.expanded.has(node.id);
      row.append(element('span', 'wm-json-punctuation', open ? opening : `${opening}${node.children.length ? ' … ' : ''}${closing}${comma}`));
      row.append(element('span', 'wm-json-count', description(node)));
    } else {
      const source = nodeSource(this.doc, node.id);
      row.append(element('span', `wm-json-value wm-json-${node.type}`, shortText(source)));
      if (comma) row.append(element('span', 'wm-json-punctuation', comma));
      if (source.length > 220) row.append(element('span', 'wm-json-count', 'open Selected value below for full text'));
    }
    if (node.duplicateKey) row.append(element('span', 'wm-json-duplicate', 'duplicate key'));
    if (node.depth > 32) row.append(element('span', 'wm-json-count', `depth ${node.depth}`));
    return row;
  }

  renderStructuredRowContent(row, node) {
    const expanded = this.state.expanded.has(node.id);
    if (this.format === 'xml') {
      if (node.type === 'document') {
        row.append(element('span', 'wm-json-punctuation', 'XML document'));
      } else if (node.type === 'element') {
        const content = node.children.length && !expanded ? `<${node.name}> … </${node.name}>` : `<${node.name}${node.children.length ? '>' : '/>'}`;
        row.append(element('span', 'wm-json-key', content));
      } else if (node.type === 'attribute') {
        row.append(element('span', 'wm-json-key', `${node.key}=`));
        row.append(element('span', 'wm-json-string', `"${shortText(String(node.value), 170)}"`));
      } else {
        const preview = shortText(String(node.value ?? '').replace(/\r?\n/g, ' ↵ '), 190);
        row.append(element('span', 'wm-json-array-key', `${node.key}: `));
        row.append(element('span', 'wm-json-string', preview));
      }
    } else {
      if (node.parentId === null) {
        row.append(element('span', 'wm-json-punctuation', node.type === 'array' ? 'YAML sequence' : 'YAML mapping'));
      } else {
        const parent = this.doc.nodes[node.parentId];
        const isItem = parent.type === 'array';
        row.append(element('span', isItem ? 'wm-json-array-key' : 'wm-json-key', isItem ? `- [${node.key}] ` : `${node.key}: `));
        if (isContainer(node)) {
          if (!expanded || !node.children.length) row.append(element('span', 'wm-json-punctuation', node.type === 'array' ? '[ … ]' : '{ … }'));
        } else {
          row.append(element('span', `wm-json-value wm-json-${node.type}`, shortText(explorerSource(this.doc, node.id).replace(/\r?\n/g, ' ↵ '), 220)));
        }
      }
    }
    if (isContainer(node)) row.append(element('span', 'wm-json-count', description(node)));
    if (node.anchor) row.append(element('span', 'wm-json-count', `&${node.anchor}`));
  }

  toggle(id) {
    if (this.state.expanded.has(id)) this.state.expanded.delete(id);
    else this.state.expanded.add(id);
    this.refreshRows();
    this.focusRow(id);
  }

  select(id, { reveal = true, expand = false, focus = false } = {}) {
    if (!this.doc || !this.doc.nodes[id]) return;
    this.state.selectedId = id;
    let node = this.doc.nodes[id];
    if (expand && node.children.length) this.state.expanded.add(id);
    while (node.parentId !== null) {
      this.state.expanded.add(node.parentId);
      node = this.doc.nodes[node.parentId];
    }
    this.previewPath(null);
    this.updatePath();
    this.updateInspector();
    this.refreshRows();
    if (reveal) {
      this.setMode('pretty');
      const position = (this.rowIndices.get(id) || 0) * ROW_HEIGHT;
      const height = this.tree.clientHeight || 280;
      if (position < this.tree.scrollTop || position + ROW_HEIGHT > this.tree.scrollTop + height) {
        this.tree.scrollTop = Math.max(0, position - Math.floor(height / 2));
        this.state.treeScroll = this.tree.scrollTop;
      }
      this.renderRows();
    }
    if (focus) this.focusRow(id);
    const matchIndex = this.state.searchResult ? this.state.searchResult.ids.indexOf(id) : -1;
    if (matchIndex >= 0) { this.state.searchIndex = matchIndex; this.updateSearchCount(); }
  }

  focusRow(id) {
    this.rowLayer.querySelector(`[data-json-node="${id}"]`)?.focus({ preventScroll: true });
  }

  handleTreeKey(event) {
    if (!this.doc || !['ArrowDown', 'ArrowUp', 'ArrowRight', 'ArrowLeft', 'Home', 'End', 'Enter', ' '].includes(event.key)) return;
    event.preventDefault();
    const id = this.state.selectedId;
    const node = this.doc.nodes[id];
    const index = this.rowIndices.get(id) ?? 0;
    let target = id;
    if (event.key === 'ArrowRight') {
      if (node.children.length && !this.state.expanded.has(id)) this.toggle(id);
      else if (node.children.length) target = node.children[0];
    } else if (event.key === 'ArrowLeft') {
      if (node.children.length && this.state.expanded.has(id)) this.toggle(id);
      else if (node.parentId !== null) target = node.parentId;
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      const step = event.key === 'ArrowDown' ? 1 : -1;
      for (let i = index + step; i >= 0 && i < this.rows.length; i += step) {
        if (!this.rows[i].close) { target = this.rows[i].id; break; }
      }
    } else if (event.key === 'Home') target = this.doc.rootId;
    else if (event.key === 'End') {
      for (let i = this.rows.length - 1; i >= 0; i -= 1) if (!this.rows[i].close) { target = this.rows[i].id; break; }
    } else if (node.children.length) this.toggle(id);
    this.select(target, { focus: true });
  }

  updatePath() {
    if (!this.doc) return;
    const valid = this.format === 'xml' || validateRootName(this.state.rootDraft);
    this.rootInput.setAttribute('aria-invalid', String(!valid));
    this.rootError.hidden = valid;
    this.copyPathButton.disabled = !valid;
    this.path.textContent = explorerPath(this.doc, this.state.selectedId, this.state.rootName);
    this.updateSelectedPreview();
    const ids = [];
    let node = this.doc.nodes[this.state.selectedId];
    let duplicate = false;
    while (node) {
      ids.push(node.id);
      duplicate ||= node.duplicateKey;
      node = node.parentId === null ? null : this.doc.nodes[node.parentId];
    }
    ids.reverse();
    this.hiddenAncestors = ids.length > 9 ? ids.slice(1, -6) : [];
    const visible = this.hiddenAncestors.length ? [ids[0], null, ...ids.slice(-6)] : ids;
    this.crumbs.replaceChildren();
    visible.forEach((id, index) => {
      if (index) this.crumbs.append(element('span', 'wm-json-crumb-separator', '›'));
      if (id === null) {
        const more = button(`… ${this.hiddenAncestors.length} levels`, 'ancestors', 'wm-json-crumb');
        more.setAttribute('aria-haspopup', 'dialog');
        this.crumbs.append(more);
      } else {
        const current = this.doc.nodes[id];
        const label = `${shortText(explorerLabel(this.doc, current.id), 60)}${isContainer(current) ? ' ▾' : ''}`;
        const crumb = button(label, 'crumb', 'wm-json-crumb');
        crumb.dataset.jsonId = id;
        if (id === this.state.selectedId) crumb.setAttribute('aria-current', 'location');
        if (isContainer(current)) crumb.setAttribute('aria-haspopup', 'dialog');
        this.crumbs.append(crumb);
      }
    });
    this.note.hidden = !this.doc.duplicateKeyCount && !this.doc.aliasCount;
    this.note.textContent = this.doc.duplicateKeyCount
      ? `${duplicate ? 'This selection has' : 'This JSON contains'} duplicate object keys. A JavaScript path cannot distinguish repeated keys; normal JSON parsing keeps the last value. Copy Value preserves the exact selected occurrence.`
      : (this.doc.aliasCount ? 'YAML aliases are shown as references (not expanded), to prevent circular navigation. Copy Original preserves all anchors and aliases.' : '');
  }

  updateSelectedPreview() {
    if (!this.doc) return;
    const value = previewValue(this.doc, this.state.selectedId);
    this.selectedPreview.textContent = `— ${value}`;
    this.selectedPreview.title = value;
  }

  previewPath(id) {
    this.previewId = id;
    if (this.doc) this.updateSelectedPreview();
    this.hoverPath.textContent = id === null || !this.doc
      ? 'Hover to preview a path · click a row to select it'
      : `Hover: ${explorerPath(this.doc, id, this.state.rootName)} — ${previewValue(this.doc, id)}`;
  }

  updateInspector() {
    if (!this.doc) return;
    const node = this.doc.nodes[this.state.selectedId];
    this.inspector.querySelector('summary').textContent = `Selected value · ${node.type}${isContainer(node) ? ` · ${description(node)}` : ''}`;
    this.inspector.querySelector('pre').textContent = this.inspector.open ? explorerSource(this.doc, node.id) : '';
  }

  openMenu(id, ancestorIds = null) {
    this.closeMenu();
    this.menu = { id, ids: ancestorIds || this.doc.nodes[id].children, ancestors: !!ancestorIds, page: 0, filtered: [], filter: '' };
    this.menuElement.replaceChildren();
    this.menuElement.hidden = false;
    const heading = element('div', 'wm-json-menu-heading');
    heading.append(element('strong', '', ancestorIds ? 'Choose an ancestor' : `Inside ${shortText(explorerLabel(this.doc, id), 80)}`));
    const close = button('×', 'menu-close', 'wm-json-icon-button');
    close.setAttribute('aria-label', 'Close field menu');
    heading.append(close);
    this.menuInput = element('input', 'wm-json-menu-filter');
    this.menuInput.type = 'search';
    this.menuInput.placeholder = ancestorIds ? 'Find an ancestor' : 'Find a field or index';
    this.menuInput.setAttribute('aria-label', this.menuInput.placeholder);
    this.menuList = element('div', 'wm-json-menu-list');
    this.menuPager = element('div', 'wm-json-menu-pager');
    this.menuElement.append(heading, this.menuInput, this.menuList, this.menuPager);
    this.menuInput.addEventListener('input', () => {
      if (!this.menu) return;
      this.menu.filter = this.menuInput.value.toLowerCase();
      this.menu.page = 0;
      this.filterMenu();
    });
    this.menuInput.addEventListener('keydown', event => {
      if (event.key === 'ArrowDown' || event.key === 'Enter') {
        event.preventDefault();
        this.menuList.querySelector('button')?.focus();
      }
    });
    this.filterMenu();
    this.menuInput.focus({ preventScroll: true });
  }

  filterMenu() {
    const query = this.menu.filter.trim();
    this.menu.filtered = !query ? this.menu.ids : this.menu.ids.filter(id => {
      const node = this.doc.nodes[id];
      return explorerLabel(this.doc, node.id).toLowerCase().includes(query)
        || (!isContainer(node) && String(node.value).toLowerCase().includes(query));
    });
    this.renderMenuItems();
  }

  renderMenuItems() {
    if (!this.menu) return;
    const total = this.menu.filtered.length;
    this.menu.page = Math.max(0, Math.min(this.menu.page, Math.max(0, Math.ceil(total / MENU_PAGE_SIZE) - 1)));
    const start = this.menu.page * MENU_PAGE_SIZE;
    this.menuList.replaceChildren();
    for (const id of this.menu.filtered.slice(start, start + MENU_PAGE_SIZE)) {
      const node = this.doc.nodes[id];
      const item = button('', 'menu-node', 'wm-json-menu-item');
      item.dataset.jsonId = id;
      item.append(element('span', 'wm-json-menu-key', shortText(explorerLabel(this.doc, node.id), 120)));
      item.append(element('span', 'wm-json-menu-type', isContainer(node) ? description(node) : shortText(explorerSource(this.doc, id), 70)));
      this.menuList.append(item);
    }
    if (!total) this.menuList.append(element('div', 'wm-json-menu-empty', this.menu.ids.length ? 'No matching fields' : 'This container is empty'));
    const previous = button('Previous', 'menu-back');
    previous.disabled = start === 0;
    const next = button('Next', 'menu-next');
    next.disabled = start + MENU_PAGE_SIZE >= total;
    this.menuPager.replaceChildren(previous, element('span', '', total ? `${start + 1}–${Math.min(start + MENU_PAGE_SIZE, total)} of ${total.toLocaleString()}` : '0 fields'), next);
  }

  closeMenu(restoreFocus = false) {
    if (!this.menu) return;
    const id = this.menu.id;
    this.menu = null;
    this.menuElement.hidden = true;
    this.menuElement.replaceChildren();
    if (restoreFocus) this.crumbs.querySelector(`[data-json-id="${id}"]`)?.focus({ preventScroll: true });
  }

  scheduleSearch(navigate) {
    clearTimeout(this.searchTimer);
    this.searchSerial += 1;
    this.state.searchResult = null;
    this.state.searchIndex = -1;
    this.matches.clear();
    this.searchCount.textContent = this.state.query.trim() ? 'Searching…' : '';
    this.previousMatch.disabled = this.nextMatch.disabled = true;
    this.renderRows();
    this.searchTimer = setTimeout(() => this.runSearch(navigate), 140);
  }

  runSearch(navigate) {
    clearTimeout(this.searchTimer);
    if (!this.doc || this.disposed) return;
    const serial = ++this.searchSerial;
    const query = this.state.query.trim();
    this.state.searchResult = null;
    this.state.searchIndex = -1;
    this.matches.clear();
    if (!query) {
      this.updateSearchCount();
      this.renderRows();
      return;
    }
    this.searchCount.textContent = 'Searching…';
    const scan = this.format === 'json'
      ? createJSONSearch(this.doc, query, { limit: SEARCH_LIMIT, rootName: this.state.rootName })
      : structuredSearch(this.doc, query, { limit: SEARCH_LIMIT, rootName: this.state.rootName });
    const step = () => {
      if (this.disposed || serial !== this.searchSerial) return;
      const result = scan.step(750);
      if (!result.done) { this.searchTimer = setTimeout(step, 0); return; }
      this.state.searchResult = { ids: result.ids, total: result.total, truncated: result.truncated };
      this.matches = new Set(result.ids);
      const existing = result.ids.indexOf(this.state.selectedId);
      this.state.searchIndex = existing >= 0 ? existing : (result.ids.length ? 0 : -1);
      this.updateSearchCount();
      if (navigate && result.ids.length) this.select(result.ids[this.state.searchIndex]);
      else this.renderRows();
    };
    this.searchTimer = setTimeout(step, 0);
  }

  updateSearchCount() {
    const result = this.state.searchResult;
    const count = result ? result.ids.length : 0;
    this.previousMatch.disabled = this.nextMatch.disabled = count === 0;
    if (!this.state.query.trim()) this.searchCount.textContent = '';
    else if (!result) this.searchCount.textContent = 'Searching…';
    else if (!result.total) this.searchCount.textContent = 'No matches';
    else if (result.truncated) this.searchCount.textContent = `${this.state.searchIndex + 1} / ${count.toLocaleString()} shown · ${result.total.toLocaleString()} matches; narrow your search`;
    else this.searchCount.textContent = `${this.state.searchIndex + 1} / ${count.toLocaleString()}`;
  }

  moveMatch(direction) {
    const result = this.state.searchResult;
    if (!result || !result.ids.length) return;
    this.state.searchIndex = (this.state.searchIndex + direction + result.ids.length) % result.ids.length;
    this.select(result.ids[this.state.searchIndex]);
    this.updateSearchCount();
  }

  async copy(action) {
    let text = this.entry.raw;
    let label = this.format.toUpperCase();
    if (action === 'copy-path') {
      if (!this.doc || (this.format !== 'xml' && !validateRootName(this.state.rootDraft))) return;
      text = explorerPath(this.doc, this.state.selectedId, this.state.rootName);
      label = 'Path';
    } else if (action === 'copy-value') {
      if (!this.doc) return;
      text = explorerSource(this.doc, this.state.selectedId);
      label = 'Value';
    }
    try {
      await copyText(text);
      if (!this.disposed) this.announce(`${label} copied.`);
    } catch (error) {
      if (!this.disposed) this.announce(error.message, true);
    }
  }

  announce(message, error = false) {
    this.feedback.textContent = message || `Copy ${this.format === 'json' ? 'JSON' : 'Original'} keeps the original ${this.entry.standalone ? 'data' : 'response'}. Copy Path uses the selected path.`;
    this.feedback.classList.toggle('is-error', error);
  }

  dispose() {
    this.disposed = true;
    this.searchSerial += 1;
    clearTimeout(this.searchTimer);
    if (this.modeInitialized) this.captureScroll();
    this.listeners.forEach(remove => remove());
    this.resizeObserver?.disconnect();
    this.closeMenu();
  }
}

export function unmountFeed(feed) {
  for (const [host, viewer] of mounted) {
    if (!host.isConnected || (feed && feed.contains(host))) {
      viewer.dispose();
      mounted.delete(host);
    }
  }
}

export function mountFeed(feed, messages) {
  if (!feed || !Array.isArray(messages)) return;
  unmountFeed(null);
  feed.querySelectorAll('.work-mode-json-explorer[data-work-json-index]').forEach(host => {
    if (mounted.has(host)) return;
    const message = messages[Number(host.dataset.workJsonIndex)];
    if (!message || message.role !== 'ai' || typeof message.text !== 'string') return;
    let entry = entries.get(message);
    if (!entry || entry.raw !== message.text || entry.format !== (host.dataset.workJsonFormat || 'json')) {
      entry = { raw: message.text, format: host.dataset.workJsonFormat || 'json', document: null, pending: null, state: initialState() };
      entries.set(message, entry);
    }
    mounted.set(host, new JSONExplorer(host, entry));
  });
}

// Standalone import reuses the identical explorer, copy and breadcrumb code.
// Parsed document is passed in to avoid a second parse, and no chat message is added.
export function mountStandalone(host, raw, format, document) {
  unmountStandalone(host);
  const entry = {raw, format, document: document || null, pending: null, state: initialState(), standalone: true};
  const explorer = new JSONExplorer(host, entry);
  mounted.set(host, explorer);
  return explorer;
}
export function unmountStandalone(host) {
  const existing = mounted.get(host);
  if (existing) { existing.dispose(); mounted.delete(host); }
  if (host) host.replaceChildren();
}
window.AgentGOJSONExplorer = { mountFeed, unmountFeed, mountStandalone, unmountStandalone, detectFormat: detectStructuredFormat };
window.dispatchEvent(new CustomEvent('agentgo-json-explorer-ready'));
