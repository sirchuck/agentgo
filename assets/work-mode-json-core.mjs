// Source-preserving JSON data model for the Work Mode explorer.
// Numeric values are deliberately kept as text: parsing them into JavaScript
// numbers would round large integers and lose details such as -0 or exponents.

const IDENTIFIER = /^[A-Za-z_$][A-Za-z0-9_$]*$/;
const RESERVED_ROOTS = new Set((
  'await break case catch class const continue debugger default delete do else '
  + 'enum export extends false finally for function if implements import in '
  + 'instanceof interface let new null package private protected public return '
  + 'static super switch this throw true try typeof var void while with yield'
).split(' '));

export function validateRootName(name) {
  return typeof name === 'string' && IDENTIFIER.test(name) && !RESERVED_ROOTS.has(name);
}

function quoteProperty(key) {
  return JSON.stringify(key).replace(/\u2028/g, '\\u2028').replace(/\u2029/g, '\\u2029');
}

function pathSuffix(key) {
  if (typeof key === 'number') return `[${key}]`;
  return IDENTIFIER.test(key) ? `.${key}` : `[${quoteProperty(key)}]`;
}

function checkedNode(doc, id) {
  if (!doc || !Array.isArray(doc.nodes) || !Number.isInteger(id) || !doc.nodes[id]) {
    throw new RangeError('Unknown JSON node.');
  }
  return doc.nodes[id];
}

export function nodePathSegments(doc, id) {
  const segments = [];
  let node = checkedNode(doc, id);
  while (node.parentId !== null) {
    segments.push(node.key);
    node = doc.nodes[node.parentId];
  }
  return segments.reverse();
}

export function formatJSONPath(doc, id, rootName = 'data') {
  if (!validateRootName(rootName)) throw new TypeError('Enter a valid JavaScript variable name.');
  return rootName + nodePathSegments(doc, id).map(pathSuffix).join('');
}

export function nodeSource(doc, id) {
  const node = checkedNode(doc, id);
  return doc.raw.slice(node.start, node.end);
}

/**
 * Parse one complete, strict JSON value without recursion or numeric coercion.
 * Nodes have stable preorder IDs and offsets into the unchanged input text.
 * Duplicate object keys remain separate nodes; duplicateKeyCount counts the
 * additional occurrences, and every member of such a group is marked.
 */
export function parseJSONDocument(raw) {
  if (typeof raw !== 'string') throw new TypeError('JSON source must be a string.');
  const nodes = [];
  const stack = [];
  let position = 0;
  let maxDepth = 0;
  let duplicateKeyCount = 0;

  function fail(message) {
    throw new SyntaxError(`${message} at character ${position + 1}.`);
  }

  function skipWhitespace() {
    while (position < raw.length) {
      const c = raw.charCodeAt(position);
      if (c !== 32 && c !== 9 && c !== 10 && c !== 13) break;
      position += 1;
    }
  }

  function readString() {
    const start = position;
    if (raw[position] !== '"') fail('Expected a quoted string');
    position += 1;
    while (position < raw.length) {
      const c = raw.charCodeAt(position);
      if (c === 34) {
        position += 1;
        // JSON.parse is used only to decode a validated string token.
        return JSON.parse(raw.slice(start, position));
      }
      if (c < 32) fail('Unescaped control character in a string');
      if (c === 92) {
        position += 1;
        const escape = raw[position];
        if (escape === 'u') {
          for (let offset = 1; offset <= 4; offset += 1) {
            const hex = raw.charCodeAt(position + offset);
            if (!((hex >= 48 && hex <= 57) || (hex >= 65 && hex <= 70) || (hex >= 97 && hex <= 102))) {
              fail('Invalid Unicode escape');
            }
          }
          position += 5;
          continue;
        }
        if (escape === undefined || !'"\\/bfnrt'.includes(escape)) fail('Invalid string escape');
      }
      position += 1;
    }
    fail('Unterminated string');
  }

  function readNumber() {
    const start = position;
    if (raw[position] === '-') position += 1;
    if (raw[position] === '0') {
      position += 1;
    } else {
      if (!(raw[position] >= '1' && raw[position] <= '9')) fail('Invalid number');
      do { position += 1; } while (raw[position] >= '0' && raw[position] <= '9');
    }
    if (raw[position] === '.') {
      position += 1;
      if (!(raw[position] >= '0' && raw[position] <= '9')) fail('Expected a digit after the decimal point');
      do { position += 1; } while (raw[position] >= '0' && raw[position] <= '9');
    }
    if (raw[position] === 'e' || raw[position] === 'E') {
      position += 1;
      if (raw[position] === '+' || raw[position] === '-') position += 1;
      if (!(raw[position] >= '0' && raw[position] <= '9')) fail('Expected an exponent digit');
      do { position += 1; } while (raw[position] >= '0' && raw[position] <= '9');
    }
    return raw.slice(start, position);
  }

  function readValue(parentId, key) {
    skipWhitespace();
    const start = position;
    const c = raw[position];
    let type;
    let value;
    if (c === '{' || c === '[') {
      type = c === '{' ? 'object' : 'array';
      position += 1;
    } else if (c === '"') {
      type = 'string';
      value = readString();
    } else if (c === '-' || (c >= '0' && c <= '9')) {
      type = 'number';
      value = readNumber();
    } else if (raw.startsWith('true', position)) {
      type = 'boolean';
      value = true;
      position += 4;
    } else if (raw.startsWith('false', position)) {
      type = 'boolean';
      value = false;
      position += 5;
    } else if (raw.startsWith('null', position)) {
      type = 'null';
      value = null;
      position += 4;
    } else {
      fail('Expected a JSON value');
    }

    const container = type === 'object' || type === 'array';
    const depth = parentId === null ? 0 : nodes[parentId].depth + 1;
    const node = {
      id: nodes.length, parentId, key, type, start,
      end: container ? null : position, depth, children: [], duplicateKey: false,
    };
    if (!container) node.value = value;
    nodes.push(node);
    maxDepth = Math.max(maxDepth, depth);

    if (parentId !== null) {
      const parent = nodes[parentId];
      parent.children.push(node.id);
      if (parent.type === 'object') {
        const keys = stack[stack.length - 1].keys;
        if (keys.has(key)) {
          nodes[keys.get(key)].duplicateKey = true;
          node.duplicateKey = true;
          duplicateKeyCount += 1;
        } else {
          keys.set(key, node.id);
        }
      }
    }

    if (container) {
      stack.push({
        node, expectValue: true, allowEnd: true,
        closing: type === 'object' ? '}' : ']',
        keys: type === 'object' ? new Map() : null,
      });
    }
  }

  readValue(null, null);
  while (stack.length) {
    const frame = stack[stack.length - 1];
    skipWhitespace();
    const c = raw[position];
    if (c === frame.closing) {
      if (frame.expectValue && !frame.allowEnd) fail('Trailing commas are not valid JSON');
      position += 1;
      frame.node.end = position;
      stack.pop();
    } else if (frame.expectValue) {
      let key = frame.node.children.length;
      if (frame.node.type === 'object') {
        key = readString();
        skipWhitespace();
        if (raw[position] !== ':') fail('Expected a colon after the property name');
        position += 1;
      }
      frame.expectValue = false;
      readValue(frame.node.id, key);
    } else if (c === ',') {
      position += 1;
      frame.expectValue = true;
      frame.allowEnd = false;
    } else {
      fail(`Expected a comma or ${frame.closing}`);
    }
  }

  skipWhitespace();
  if (position !== raw.length) fail('Unexpected text after the JSON value');
  return {raw, nodes, rootId: 0, maxDepth, duplicateKeyCount};
}

// KMP state lets path searches reuse each parent's prefix without retaining a
// full path string for every descendant (which is quadratic for deep JSON).
function buildPrefixTable(needle) {
  const table = new Uint32Array(needle.length);
  let matched = 0;
  for (let i = 1; i < needle.length; i += 1) {
    while (matched && needle[i] !== needle[matched]) matched = table[matched - 1];
    if (needle[i] === needle[matched]) matched += 1;
    table[i] = matched;
  }
  return table;
}

/**
 * Incremental literal search. Call step() between animation frames for large
 * documents. IDs are in source order; total still counts matches beyond limit.
 */
export function createJSONSearch(doc, query, {limit = 1000, rootName = 'data'} = {}) {
  checkedNode(doc, doc.rootId);
  if (!validateRootName(rootName)) throw new TypeError('Enter a valid JavaScript variable name.');
  const needle = String(query ?? '').trim().toLowerCase();
  const resultLimit = Number.isFinite(limit) ? Math.max(0, Math.floor(limit)) : 1000;
  const ids = [];
  const prefixes = buildPrefixTable(needle);
  const pathStates = needle ? new Uint32Array(doc.nodes.length) : null;
  const pathMatches = needle ? new Uint8Array(doc.nodes.length) : null;
  let cursor = needle ? 0 : doc.nodes.length;
  let total = 0;

  function advancePath(state, text) {
    for (let i = 0; i < text.length; i += 1) {
      while (state && text[i] !== needle[state]) state = prefixes[state - 1];
      if (text[i] === needle[state]) state += 1;
      if (state === needle.length) return {state: 0, matches: true};
    }
    return {state, matches: false};
  }

  function result() {
    return {ids, total, truncated: total > ids.length, done: cursor === doc.nodes.length, processed: cursor};
  }

  return {
    step(maxNodes = 1000) {
      const count = Number.isFinite(maxNodes) ? Math.max(1, Math.floor(maxNodes)) : 1000;
      const end = Math.min(doc.nodes.length, cursor + count);
      for (; cursor < end; cursor += 1) {
        const node = doc.nodes[cursor];
        const inheritedMatch = node.parentId !== null && pathMatches[node.parentId];
        if (inheritedMatch) {
          pathMatches[node.id] = 1;
        } else {
          const state = node.parentId === null ? 0 : pathStates[node.parentId];
          const fragment = node.parentId === null ? rootName : pathSuffix(node.key);
          const path = advancePath(state, fragment.toLowerCase());
          pathStates[node.id] = path.state;
          pathMatches[node.id] = path.matches ? 1 : 0;
        }

        const keyMatches = node.key !== null && String(node.key).toLowerCase().includes(needle);
        const valueMatches = node.type !== 'object' && node.type !== 'array'
          && String(node.value).toLowerCase().includes(needle);
        if (pathMatches[node.id] || keyMatches || valueMatches) {
          total += 1;
          if (ids.length < resultLimit) ids.push(node.id);
        }
      }
      return result();
    },
    result,
  };
}

export function searchJSONDocument(doc, query, options = {}) {
  const search = createJSONSearch(doc, query, options);
  let state = search.result();
  while (!state.done) state = search.step(10000);
  return {ids: state.ids, total: state.total, truncated: state.truncated};
}
