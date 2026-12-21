// AM-014 · XML and conservative YAML navigation for AgentGO Work Mode.
// All input is treated as inert text: no evaluation, remote entities or custom YAML tags.
// The unchanged original text is retained separately for Copy Original.

const NODE_LIMIT = 120000;
const DEPTH_LIMIT = 120;
const INPUT_LIMIT = 5_000_000;
const XML_NAME = /^[A-Za-z_][A-Za-z0-9_.:-]*$/;
const JS_KEY = /^[A-Za-z_$][A-Za-z0-9_$]*$/;

const idSuffix = key => typeof key === 'number' ? `[${key}]` : JS_KEY.test(key) ? `.${key}` : `[${JSON.stringify(key)}]`;

export function isStructureNode(node) {
  return ['object', 'array', 'document', 'element'].includes(node?.type);
}

export function structuredNodeSource(doc, id) {
  const n = doc.nodes[id];
  if (!n) return '';
  if (id === doc.rootId) return doc.raw;
  if (doc.format === 'xml' && n.type === 'element' && n.domNode) return new XMLSerializer().serializeToString(n.domNode);
  return typeof n.source === 'string' ? n.source : String(n.value ?? '');
}

export function structuredPath(doc, id, rootName = 'data') {
  let n = doc.nodes[id];
  if (!n) return '';
  if (doc.format === 'xml') return n.xpath || '/';
  const parts = [];
  while (n.parentId !== null) {
    parts.unshift(n.key);
    n = doc.nodes[n.parentId];
  }
  return rootName + parts.map(idSuffix).join('');
}

export function structuredNodeLabel(doc, id) {
  const n = doc.nodes[id];
  if (id === doc.rootId) return 'Root';
  if (doc.format === 'xml') return n.key || n.name || n.type;
  return typeof n.key === 'number' ? `[${n.key}]` : (n.key === '' ? '""' : n.key);
}

export function structuredSearch(doc, query, {limit = 2000, rootName = 'data'} = {}) {
  const needle = String(query || '').trim().toLowerCase();
  const ids = [];
  let cursor = needle ? 0 : doc.nodes.length;
  let total = 0;
  return {
    step(maxNodes = 750) {
      const end = Math.min(doc.nodes.length, cursor + maxNodes);
      while (cursor < end) {
        const node = doc.nodes[cursor++];
        const found = structuredNodeLabel(doc, node.id).toLowerCase().includes(needle)
          || String(node.value ?? '').toLowerCase().includes(needle)
          || (node.type !== 'string' && structuredPath(doc, node.id, rootName).toLowerCase().includes(needle));
        if (found) {
          total += 1;
          if (ids.length < limit) ids.push(node.id);
        }
      }
      return {ids, total, truncated: total > ids.length, done: cursor >= doc.nodes.length};
    },
  };
}

function xpathLiteral(value) {
  const text = String(value);
  if (!text.includes("'")) return `'${text}'`;
  if (!text.includes('"')) return `"${text}"`;
  return `concat(${text.split("'").map((part, idx) => (idx ? `,"'",` : '') + `'${part}'`).join('')})`;
}

function xpathElementSegment(el) {
  const name = el.localName || el.nodeName;
  if (el.namespaceURI) return `*[local-name()=${xpathLiteral(name)} and namespace-uri()=${xpathLiteral(el.namespaceURI)}]`;
  return el.nodeName;
}

function xpathPosition(node, kind) {
  const parent = node.parentNode;
  if (!parent) return '';
  let same = 0;
  let place = 0;
  for (const item of parent.childNodes) {
    let match;
    if (kind === 'element') match = item.nodeType === 1 && item.localName === node.localName && item.namespaceURI === node.namespaceURI;
    else if (kind === 'text') match = item.nodeType === 3 || item.nodeType === 4;
    else match = item.nodeType === node.nodeType;
    if (match) {
      same += 1;
      if (item === node) place = same;
    }
  }
  return same > 1 || place > 1 ? `[${place}]` : '';
}

export function parseXMLDocument(raw) {
  if (typeof raw !== 'string' || raw.length > INPUT_LIMIT) throw new SyntaxError('XML input is too large.');
  if (/<!\s*DOCTYPE\b/i.test(raw) || /<!\s*ENTITY\b/i.test(raw)) throw new SyntaxError('XML documents with DTDs or entity declarations are not opened in the explorer.');
  if (typeof DOMParser !== 'function') throw new Error('XML parsing is not available in this browser.');
  const parser = new DOMParser();
  const xml = parser.parseFromString(raw, 'application/xml');
  if (!xml.documentElement || xml.getElementsByTagName('parsererror').length || xml.documentElement.localName === 'parsererror') throw new SyntaxError('Invalid XML.');
  const nodes = [{id: 0, parentId: null, key: null, type: 'document', name: 'Root', depth: 0, children: [], xpath: '/', source: raw}];
  const stack = [];
  for (let i = xml.childNodes.length - 1; i >= 0; i -= 1) stack.push({dom: xml.childNodes[i], parentId: 0, depth: 1});
  while (stack.length) {
    const {dom, parentId, depth} = stack.pop();
    if (depth > DEPTH_LIMIT || nodes.length >= NODE_LIMIT) throw new SyntaxError('XML exceeds the explorer navigation limits.');
    if (dom.nodeType === 10) continue; // Never resolve DTDs; they are rejected above.
    if (![1, 2, 3, 4, 7, 8].includes(dom.nodeType)) continue;
    if ((dom.nodeType === 3 || dom.nodeType === 4) && !dom.nodeValue.trim()) continue; // Skip indentation-only text.
    if (dom.nodeType === 2 && /^xmlns(?::|$)/.test(dom.nodeName)) continue;
    const parent = nodes[parentId];
    const parentXPath = parent.xpath === '/' ? '' : parent.xpath;
    let key, type, xpath, value, source;
    if (dom.nodeType === 1) {
      key = dom.nodeName;
      type = 'element';
      xpath = `${parentXPath}/${xpathElementSegment(dom)}${xpathPosition(dom, 'element')}`;
      value = dom.children.length ? '' : (dom.textContent || '');
      source = ''; // Serialize only if the user actually copies the element.
    } else if (dom.nodeType === 2) {
      key = `@${dom.nodeName}`;
      type = 'attribute';
      const segment = dom.namespaceURI ? `@*[local-name()=${xpathLiteral(dom.localName)} and namespace-uri()=${xpathLiteral(dom.namespaceURI)}]` : `@${dom.nodeName}`;
      xpath = `${parentXPath}/${segment}`;
      value = dom.value;
      source = dom.value;
    } else {
      const typeLabel = (dom.nodeType === 3 || dom.nodeType === 4) ? 'text' : (dom.nodeType === 8 ? 'comment' : 'instruction');
      const expression = typeLabel === 'text' ? 'text()' : (typeLabel === 'comment' ? 'comment()' : 'processing-instruction()');
      type = typeLabel;
      key = typeLabel === 'text' ? '#text' : typeLabel === 'comment' ? '#comment' : `?${dom.nodeName}`;
      xpath = `${parentXPath}/${expression}${xpathPosition(dom, typeLabel === 'text' ? 'text' : typeLabel)}`;
      value = dom.nodeValue || '';
      source = value;
    }
    const item = {id: nodes.length, parentId, key, name: dom.nodeName, type, value, source, xpath, depth, children: []};
    if (dom.nodeType === 1) item.domNode = dom;
    nodes.push(item);
    parent.children.push(item.id);
    if (dom.nodeType === 1) {
      // Present attributes before children; preserve the original order among elements and mixed content.
      for (let i = dom.childNodes.length - 1; i >= 0; i -= 1) stack.push({dom: dom.childNodes[i], parentId: item.id, depth: depth + 1});
      for (let i = dom.attributes.length - 1; i >= 0; i -= 1) stack.push({dom: dom.attributes[i], parentId: item.id, depth: depth + 1});
    }
  }
  if (!nodes.some(n => n.type === 'element')) throw new SyntaxError('No XML root element.');
  return {format: 'xml', raw, nodes, rootId: 0, duplicateKeyCount: 0};
}

// YAML: an intentionally conservative, non-executing navigation parser. Only
// structurally unambiguous mappings and sequences are admitted automatically.
// Unsupported YAML constructs are rejected rather than guessed or corrupted.
function stripComment(text) {
  let quote = '', depth = 0;
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i];
    if (quote === "'") {
      if (ch === "'" && text[i + 1] === "'") { i++; continue; }
      if (ch === "'") quote = '';
    } else if (quote === '"') {
      if (ch === '\\') i++;
      else if (ch === '"') quote = '';
    } else if (ch === '"' || ch === "'") quote = ch;
    else if (ch === '[' || ch === '{') depth++;
    else if (ch === ']' || ch === '}') depth--;
    else if (ch === '#' && (i === 0 || /\s/.test(text[i - 1]))) return text.slice(0, i).trimEnd();
  }
  return text.trimEnd();
}

function findMapColon(value) {
  let quote = '', depth = 0;
  for (let i = 0; i < value.length; i += 1) {
    const ch = value[i];
    if (quote === "'") {
      if (ch === "'" && value[i + 1] === "'") { i++; continue; }
      if (ch === "'") quote = '';
    } else if (quote === '"') {
      if (ch === '\\') i++;
      else if (ch === '"') quote = '';
    } else if (ch === '"' || ch === "'") quote = ch;
    else if (ch === '[' || ch === '{') depth++;
    else if (ch === ']' || ch === '}') depth--;
    else if (ch === ':' && !depth && (i === value.length - 1 || /\s/.test(value[i + 1]))) return i;
  }
  return -1;
}

function parseKey(raw) {
  const key = raw.trim();
  if (!key || /^[?!]/.test(key)) throw new SyntaxError('Unsupported YAML mapping key.');
  if (key.startsWith('"')) {
    try { const parsed = JSON.parse(key); if (typeof parsed === 'string') return parsed; } catch (_) {}
    throw new SyntaxError('Invalid quoted YAML key.');
  }
  if (key.startsWith("'")) {
    if (key.length < 2 || !key.endsWith("'")) throw new SyntaxError('Invalid quoted YAML key.');
    return key.slice(1, -1).replace(/''/g, "'");
  }
  if (/[\[\]{},]/.test(key)) throw new SyntaxError('Unsupported YAML key syntax.');
  return key;
}

function splitFlow(text) {
  const out = [];
  let quote = '', depth = 0, start = 0;
  for (let i = 0; i < text.length; i += 1) {
    const c = text[i];
    if (quote === "'") {
      if (c === "'" && text[i + 1] === "'") { i++; continue; }
      if (c === "'") quote = '';
    } else if (quote === '"') {
      if (c === '\\') i++;
      else if (c === '"') quote = '';
    } else if (c === "'" || c === '"') quote = c;
    else if (c === '[' || c === '{') depth++;
    else if (c === ']' || c === '}') { if (depth < 1) throw new SyntaxError('Invalid YAML flow delimiters.'); depth--; }
    else if (c === ',' && depth === 0) { out.push(text.slice(start, i).trim()); start = i + 1; }
  }
  if (depth || quote) throw new SyntaxError('Unclosed YAML flow structure.');
  const last = text.slice(start).trim();
  if (last) out.push(last);
  else if (out.length) throw new SyntaxError('Trailing YAML flow comma.');
  return out;
}

function parseScalar(raw) {
  const text = raw.trim();
  if (!text) return {type: 'null', value: null};
  if (text.startsWith('!') || text.startsWith('%') || text.startsWith('`')) throw new SyntaxError('Unsupported YAML tag or directive.');
  if (text.startsWith('"')) {
    try { return {type: 'string', value: JSON.parse(text)}; } catch (_) { throw new SyntaxError('Invalid YAML quoted scalar.'); }
  }
  if (text.startsWith("'")) {
    if (text.length < 2 || !text.endsWith("'")) throw new SyntaxError('Invalid YAML single quote.');
    return {type: 'string', value: text.slice(1, -1).replace(/''/g, "'")};
  }
  if (/^(?:null|Null|NULL|~)$/.test(text)) return {type: 'null', value: null};
  if (/^(?:true|false|True|False|TRUE|FALSE)$/.test(text)) return {type: 'boolean', value: /^true$/i.test(text)};
  if (/^[-+]?(?:(?:0|[1-9][\d_]*)|0x[\da-fA-F_]+|0o[0-7_]+)(?:\.[\d_]+)?(?:[eE][-+]?\d+)?$/.test(text)) return {type: 'number', value: text};
  if (/^[\[{]/.test(text) || /^\s*[\]}]/.test(text) || /:\s/.test(text)) throw new SyntaxError('Ambiguous or unsupported YAML scalar.');
  return {type: 'string', value: text};
}

export function parseYAMLDocument(raw, { requireConfidence = true } = {}) {
  if (typeof raw !== 'string' || raw.length > INPUT_LIMIT) throw new SyntaxError('YAML input is too large.');
  const rows = [];
  const re = /[^\n]*(?:\n|$)/g;
  let match;
  while ((match = re.exec(raw)) && match[0]) {
    const line = match[0].replace(/\r?\n$/, '');
    if (/^\s*\t/.test(line)) throw new SyntaxError('Tabs are not accepted for YAML indentation.');
    const indent = (/^ */.exec(line) || [''])[0].length;
    const body = stripComment(line.slice(indent));
    rows.push({indent, body, raw: line, offset: match.index});
    if (re.lastIndex >= raw.length) break;
  }
  const items = rows.filter(row => row.body.trim());
  let explicit = false;
  while (items.length && /^(?:---|%YAML\s+\d+\.\d+)$/.test(items[0].body.trim())) {
    explicit = true; items.shift();
  }
  if (items.length && items[items.length - 1].body.trim() === '...') items.pop();
  if (!items.length) throw new SyntaxError('No YAML values.');
  if (items.some(row => /^(?:---|\.\.\.|%YAML\b|%TAG\b)$/.test(row.body.trim()))) throw new SyntaxError('Multiple YAML documents are not navigated.');
  if (items[0].indent !== 0) throw new SyntaxError('YAML root must start at column one.');
  const firstSeq = /^-(?:\s|$)/.test(items[0].body);
  if (!firstSeq && findMapColon(items[0].body) < 1) throw new SyntaxError('YAML root is not a mapping or sequence.');
  // Find the next equal-or-less-indented line in linear time for subtree copies.
  const nextDedent = new Array(items.length).fill(items.length);
  const indentStack = [];
  for (let idx = items.length - 1; idx >= 0; idx--) {
    while (indentStack.length && items[indentStack[indentStack.length - 1]].indent > items[idx].indent) indentStack.pop();
    if (indentStack.length) nextDedent[idx] = indentStack[indentStack.length - 1];
    indentStack.push(idx);
  }
  const rowIndexes = new Map(items.map((row, idx) => [row, idx]));
  const nodes = [{id:0,parentId:null,key:null,type:firstSeq?'array':'object',depth:0,children:[],source:raw,value:null}];
  const frames = [{id:0,indent:-1,keys:new Set()}];
  const seenAnchors = new Set();
  let aliasCount = 0, mapKeys = 0, nested = false, listCount = 0;
  const yamlNodeLimit = 100000;

  function add(parentId,key,kind,source,value,depth) {
    if (nodes.length >= yamlNodeLimit || depth > DEPTH_LIMIT) throw new SyntaxError('YAML exceeds explorer limits.');
    const parent = nodes[parentId];
    if (parent.type === 'pending') parent.type = typeof key === 'number' ? 'array' : 'object';
    if (parent.type !== (typeof key === 'number' ? 'array' : 'object')) throw new SyntaxError('Mixed YAML mapping and sequence.');
    const entry = {id:nodes.length,parentId,key,type:kind,children:[],depth,value,source};
    nodes.push(entry);parent.children.push(entry.id);
    return entry;
  }

  function addValue(parentId,key,text,depth,meta={}) {
    let value = text.trim();
    let anchor = null;
    if (value.startsWith('&')) {
      const m = /^&([\w-]+)(?:\s+|$)/.exec(value);
      if (!m) throw new SyntaxError('Malformed YAML anchor.');
      anchor = m[1]; seenAnchors.add(anchor); value = value.slice(m[0].length).trim();
    }
    if (/^\*[\w-]+$/.test(value)) {
      aliasCount++;
      const item = add(parentId,key,'alias',text,value,depth);
      item.alias = value.slice(1); item.unknownAnchor = !seenAnchors.has(item.alias);
      return item;
    }
    if (!value) {
      const item = add(parentId,key,'pending',text,null,depth);
      if (anchor) item.anchor = anchor;
      return item;
    }
    if (value.startsWith('[') || value.startsWith('{')) {
      const buildFlow = (parentId,key,flow,depth) => {
        if (depth > DEPTH_LIMIT) throw new SyntaxError('YAML flow is too deep.');
        const array = flow.startsWith('['), closer = array?']':'}';
        if (!flow.endsWith(closer)) throw new SyntaxError('Incomplete YAML flow collection.');
        const item = add(parentId,key,array?'array':'object',flow,null,depth);
        const entries = splitFlow(flow.slice(1,-1));
        for (let i=0; i<entries.length; i++) {
          let childKey=i, childValue=entries[i];
          if (!array) {
            const colon = findMapColon(entries[i]);
            if (colon < 1) throw new SyntaxError('Invalid YAML flow mapping.');
            childKey=parseKey(entries[i].slice(0,colon));childValue=entries[i].slice(colon+1).trim();
          }
          if (childValue.startsWith('[') || childValue.startsWith('{')) buildFlow(item.id,childKey,childValue,depth+1);
          else {
            const parsed = parseScalar(childValue);
            add(item.id,childKey,parsed.type,childValue,parsed.value,depth+1);
          }
        }
        return item;
      };
      const item = buildFlow(parentId,key,value,depth);
      if (anchor) item.anchor=anchor;
      return item;
    }
    if (/^[|>][+-]?\d?$/.test(value)) {
      const item = add(parentId,key,'string',text,'',depth);
      item.blockStyle=value;
      return item;
    }
    const parsed = parseScalar(value);
    const item = add(parentId,key,parsed.type,text,parsed.value,depth);
    if (anchor) item.anchor=anchor;
    return item;
  }

  for (let index=0;index<items.length;index++) {
    const row = items[index];
    const indent=row.indent;
    const content=row.body.trim();
    if (/[\t]/.test(row.raw.slice(0,indent))) throw new SyntaxError('YAML indentation must use spaces.');
    while(frames.length>1 && indent <= frames[frames.length-1].indent) {
      const frame=frames.pop();
      if (nodes[frame.id].type==='pending') nodes[frame.id].type='null';
    }
    let frame=frames[frames.length-1], parent=nodes[frame.id];
    if (frames.length>1 && indent <= frame.indent) throw new SyntaxError('YAML indentation mismatch.');
    if (indent>0) nested=true;
    if (/^-(?:\s|$)/.test(content)) {
      if (parent.type==='pending') parent.type='array';
      if(parent.type!=='array') throw new SyntaxError('YAML sequence item inside mapping without a key.');
      const key=parent.children.length;
      const tail=content.slice(1).trim();
      listCount++;
      if(tail && findMapColon(tail)>0) {
        const object=add(parent.id,key,'object',tail,null,parent.depth+1);
        object._header = row; object._inlineContainer = true;
        frames.push({id:object.id,indent,keys:new Set()});
        const c=findMapColon(tail);
        const field=parseKey(tail.slice(0,c));
        frames[frames.length-1].keys.add(field);
        const value=tail.slice(c+1).trim();
        const child=addValue(object.id,field,value,object.depth+1);
        if(child.type==='pending') { child._header=row; frames.push({id:child.id,indent:indent+1,keys:new Set()}); }
        mapKeys++;
      } else {
        const item=addValue(parent.id,key,tail,parent.depth+1);
        if(item.type==='pending') { item._header=row; frames.push({id:item.id,indent,keys:new Set()}); }
      }
    } else {
      const colon=findMapColon(content);
      if(colon<1) throw new SyntaxError('Ambiguous or unsupported YAML mapping syntax.');
      if(parent.type==='pending') parent.type='object';
      if(parent.type!=='object') throw new SyntaxError('Mapping key inside a YAML sequence without an item.');
      const key=parseKey(content.slice(0,colon));
      if(frame.keys.has(key)) throw new SyntaxError('Duplicate YAML mapping key.');
      frame.keys.add(key);mapKeys++;
      const tail=content.slice(colon+1).trim();
      const item=addValue(parent.id,key,tail,parent.depth+1);
      if(item.type==='pending') { item._header=row; frames.push({id:item.id,indent,keys:new Set()}); }
      if(item.blockStyle) {
        const literal=item.blockStyle.startsWith('|');
        const afterHeader=row.offset + row.raw.length + (raw[row.offset+row.raw.length]==='\r'?2:raw[row.offset+row.raw.length]==='\n'?1:0);
        const endItem=nextDedent[index];
        const endOffset=endItem<items.length?items[endItem].offset:raw.length;
        const blockRaw=raw.slice(afterHeader,endOffset).replace(/\r?\n$/, '');
        const contentLines=blockRaw.split(/\r?\n/);
        const meaningful=contentLines.filter(x=>x.trim());
        const blockIndent=meaningful.length?meaningful.reduce((m,x)=>Math.min(m,(/^ */.exec(x)||[''])[0].length),Infinity):0;
        if(blockIndent<=indent) throw new SyntaxError('YAML literal block is not indented.');
        const block=contentLines.map(line=>line.trim()?line.slice(blockIndent):'');
        item.value=literal?block.join('\n'):block.join(' ').replace(/\s+/g,' ');
        item.source=tail+'\n'+block.join('\n');
        index=endItem-1;
      }
    }
  }
  for(const f of frames) if(nodes[f.id].type==='pending') nodes[f.id].type='null';
  // Copy Value on a YAML container should give the selected subtree rather than
  // the empty text after its parent key. Retain original formatting when possible.
  for (const item of nodes) {
    if (!item._header || !isStructureNode(item)) continue;
    const header=item._header;
    const rowIndex=rowIndexes.get(header);
    const nextIndex=rowIndex===undefined?items.length:nextDedent[rowIndex];
    const end=nextIndex<items.length?items[nextIndex].offset:raw.length;
    const before=header.offset+header.raw.length;
    const after=before+(raw[before]==='\r'?2:raw[before]==='\n'?1:0);
    if (item._inlineContainer) {
      const span=raw.slice(header.offset,end).replace(/\r?\n$/, '').split(/\r?\n/);
      item.source=[span[0].slice(header.indent).replace(/^-\s*/,''),...span.slice(1).map(line=>line.trim()?line.slice(Math.min(header.indent+2,(/^ */.exec(line)||[''])[0].length)):line)].join('\n');
    } else {
      const span=raw.slice(after,end).replace(/\r?\n$/, '').split(/\r?\n/);
      const levels=span.filter(line=>line.trim()).map(line=>(/^ */.exec(line)||[''])[0].length);
      const remove=levels.length?levels.reduce((m,n)=>Math.min(m,n),Infinity):0;
      item.source=span.map(line=>line.trim()?line.slice(remove):line).join('\n');
    }
    delete item._header;
    delete item._inlineContainer;
  }
  // Even valid YAML-like text may be ordinary conversation. Require an explicit
  // document marker or multiple meaningful fields with nested structure.
  const simpleKeys = items.every(row => {
    const value = row.body.trim().replace(/^-\s+/, '');
    const index = findMapColon(value);
    return index < 1 || /^(?:[A-Za-z_$][A-Za-z0-9_.-]*|\"[^\"]+\"|'[^']+')$/.test(value.slice(0,index).trim());
  });
  const confident = explicit || (nested && simpleKeys && items.length>=3 && mapKeys>=3);
  if(requireConfidence && !confident) throw new SyntaxError('YAML structure is too ambiguous for automatic detection.');
  return {format:'yaml',raw,nodes,rootId:0,duplicateKeyCount:0,aliasCount};
}

export function detectStructuredFormat(raw) {
  if(typeof raw!=='string' || !raw.trim() || raw.length > INPUT_LIMIT) return '';
  const trim=raw.trim();
  // JSON is handled by the existing strict JSON parser before this function.
  if(/^<\?xml\b/i.test(trim) || /^<[A-Za-z_][\w.:-]*(?:\s[^<>]*)?>/.test(trim)) {
    const match=/^<(?:\?xml[^>]*\?>\s*)?([A-Za-z_][\w.:-]*)/.exec(trim);
    const tag=(match?.[1]||'').toLowerCase();
    // Single HTML-formatted replies must retain their existing renderer.
    const htmlTags=new Set(['html','head','body','p','div','span','h1','h2','h3','h4','h5','h6','ul','ol','li','pre','code','table','tr','td','th','strong','em','a','blockquote']);
    if(!htmlTags.has(tag)) {
      try{parseXMLDocument(raw);return 'xml';}catch(_){}
    }
  }
  if(!/^\s*(?:---\s*\r?\n|%YAML\s+\d+\.\d+\s*\r?\n|[\w'"-][^\n]{0,150}:\s|[-]\s+[\w\[{'"-])/.test(raw)) return '';
  try {parseYAMLDocument(raw);return 'yaml';}catch(_){return '';}
}
