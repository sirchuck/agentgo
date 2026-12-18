// AG3 version 1 data model. No DOM or renderer dependency.
import {validateJoint,validateAnimation} from './ag3-animation.mjs?v=526';
export const copy = x => JSON.parse(JSON.stringify(x));
export const ext = p => String(p).toLowerCase().match(/\.(ag3|aga|agr)$/)?.[1] || '';
export const types = ['box','cylinder','tube','sphere','line','polyline','polygon','extrusion','mesh','group'];
export function validPath(p) { return typeof p==='string' && p===p.trim() && !!ext(p) && !/[\\:\0<>"|?*]/.test(p) && p.split('/')[0].toLowerCase()!=='tmp-work' && p.split('/').every(x=>x&&x===x.trim()&&!x.startsWith('.')&&!x.endsWith('.')); }
const fail = m => {throw new Error(m)};
const number = n => typeof n==='number' && Number.isFinite(n) && Math.abs(n)<=1e9;
const vec = (v,n) => Array.isArray(v)&&v.length===n&&v.every(number);
const positive = n=>number(n)&&n>0;
const object = x=>x&&typeof x==='object'&&!Array.isArray(x);
function transform(x, label) {
 for (const k of ['position','rotation']) if(x[k]!==undefined&&!vec(x[k],3))fail(`${label}: invalid ${k}`);
}
function points(p,n,min,label) {if(!Array.isArray(p)||p.length<min||p.length>10000||!p.every(v=>vec(v,n)))fail(`${label}: invalid points`);}
function profile(p,label) {
 points(p,2,3,label);let a=0;for(let i=0;i<p.length;i++){const x=p[i],y=p[(i+1)%p.length];if(x[0]===y[0]&&x[1]===y[1])fail(`${label}: repeated consecutive point`);a+=x[0]*y[1]-y[0]*x[1];}if(!Number.isFinite(a)||Math.abs(a)<1e-12)fail(`${label}: zero-area profile`);
}
function pointIDs(x,k,p,label){if(x[k]===undefined)return;if(!Array.isArray(x[k])||x[k].length!==p.length||x[k].some(id=>typeof id!=='string'||!id.trim()||id.length>200)||new Set(x[k]).size!==p.length)fail(`${label}: invalid ${k}`);}
export function validate(doc,kind) {
 if(!object(doc)||doc.version!==1||doc.units!=='mm'||typeof doc.name!=='string'||!doc.name.trim())fail('Expected version 1, name and mm units.');
 if(kind==='agr')return validateAnimation(doc,validPath,ext);
 const ids=new Set();let count=0,vertices=0;
 function base(x) {if(!object(x)||typeof x.id!=='string'||!x.id.trim()||x.id.length>200||ids.has(x.id))fail('Missing or duplicate object/instance ID.');ids.add(x.id);if(++count>2000)fail('Maximum 2000 entries per file.');transform(x,x.id);if(x.joint!==undefined)validateJoint(x.joint,x.id);if(x.name!==undefined&&typeof x.name!=='string')fail(`${x.id}: invalid name`);}
 function shape(x,depth) {
  if(depth>12)fail('Group nesting too deep.');base(x);const l=x.id;if(!types.includes(x.type))fail(`${l}: unsupported object type ${x.type}`);
  if(x.color!==undefined&&!/^#[0-9a-f]{6}$/i.test(x.color))fail(`${l}: invalid color`);
  if(x.opacity!==undefined&&(!number(x.opacity)||x.opacity<0||x.opacity>1))fail(`${l}: invalid opacity`);
  switch(x.type){
   case 'box':if(!vec(x.size,3)||!x.size.every(positive))fail(`${l}: invalid size`);break;
   case 'cylinder':case 'tube':if(!positive(x.height)||!positive(x.radius))fail(`${l}: invalid radius or height`);if(x.type==='tube'&&(!positive(x.innerRadius)||x.innerRadius>=x.radius))fail(`${l}: innerRadius must be smaller than radius`);break;
   case 'sphere':if(!positive(x.radius))fail(`${l}: invalid radius`);break;
   case 'line':case 'polyline':points(x.points,3,2,l);pointIDs(x,'pointIds',x.points,l);vertices+=x.points.length;break;
   case 'polygon':case 'extrusion':profile(x.points,l);pointIDs(x,'pointIds',x.points,l);vertices+=x.points.length;if(x.type==='extrusion'){if(!positive(x.depth))fail(`${l}: invalid depth`);if(x.holes!==undefined){if(!Array.isArray(x.holes)||x.holes.length>100)fail(`${l}: invalid holes`);for(const h of x.holes){profile(h,l);vertices+=h.length;}}}break;
   case 'mesh':points(x.vertices,3,3,l);pointIDs(x,'vertexIds',x.vertices,l);vertices+=x.vertices.length;if(!Array.isArray(x.faces)||!x.faces.length||x.faces.length>20000||!x.faces.every(f=>Array.isArray(f)&&f.length===3&&new Set(f).size===3&&f.every(i=>Number.isInteger(i)&&i>=0&&i<x.vertices.length)))fail(`${l}: invalid triangle faces`);break;
   case 'group':if(!Array.isArray(x.children))fail(`${l}: children required`);x.children.forEach(y=>shape(y,depth+1));break;
  }
  if(x.holePointIds!==undefined){if(x.type!=='extrusion'||!Array.isArray(x.holePointIds)||x.holePointIds.length!==(x.holes||[]).length)fail(`${l}: invalid holePointIds`);for(let i=0;i<x.holePointIds.length;i++){if(!Array.isArray(x.holePointIds[i]))fail(`${l}: invalid hole point IDs`);pointIDs({ids:x.holePointIds[i]},'ids',x.holes[i],l);}}
  const allIDs=[...(x.points&&Array.isArray(x.pointIds)?x.pointIds:[]),...(x.vertices&&Array.isArray(x.vertexIds)?x.vertexIds:[]),...(x.holePointIds||[]).flat()];if(new Set(allIDs).size!==allIDs.length)fail(`${l}: duplicate point IDs`);
  if(x.pointNames!==undefined&&(!object(x.pointNames)||Object.entries(x.pointNames).some(([id,name])=>!id||typeof name!=='string')))fail(`${l}: invalid pointNames`);
  if(vertices>100000)fail('Too many explicit geometry points.');
 }
 if(kind==='ag3'){if(!Array.isArray(doc.objects))fail('Expected objects array.');doc.objects.forEach(x=>shape(x,0));}
 else if(kind==='aga'){if(!Array.isArray(doc.instances))fail('Expected instances array.');for(const x of doc.instances){base(x);if(!validPath(x.file)||!['ag3','aga'].includes(ext(x.file)))fail(`${x.id}: invalid part file reference`);}}
 else fail('Unsupported 3D file type.');
 return doc;
}
export function newDoc(kind,name){if(kind==='agr')return {version:1,name,units:'mm',target:'',duration:5,loop:false,tracks:[]};return {version:1,name,units:'mm',[kind==='aga'?'instances':'objects']:[]};}
export function items(doc,kind){return kind==='agr'?doc.tracks:kind==='aga'?doc.instances:doc.objects;}
export function flatItems(doc,kind){const all=[];function visit(list,depth){for(const x of list){all.push({item:x,depth,list});if(kind==='ag3'&&x.type==='group')visit(x.children,depth+1);}}visit(items(doc,kind),0);return all;}
export function nextID(doc,kind){const used=new Set(flatItems(doc,kind).map(x=>x.item.id));let id,prefix=kind==='agr'?'track_':kind==='aga'?'instance_':'obj_';do{id=prefix+Array.from(crypto.getRandomValues(new Uint32Array(2)),n=>n.toString(16).padStart(8,'0')).join('');}while(used.has(id));return id;}
export function newItem(doc,kind,type,file){const x={id:nextID(doc,kind),name:kind==='aga'?'Part':type[0].toUpperCase()+type.slice(1),position:[0,0,0],rotation:[0,0,0]};if(kind==='aga')return {...x,file};Object.assign(x,{type,color:'#86b5d9'});switch(type){case 'box':x.size=[100,100,100];break;case 'sphere':x.radius=50;break;case 'cylinder':case 'tube':x.radius=25;x.height=100;if(type==='tube')x.innerRadius=20;break;case 'line':case 'polyline':x.points=[[0,0,0],[100,100,0]];break;case 'polygon':case 'extrusion':x.points=[[0,0],[100,0],[100,100],[0,100]];if(type==='extrusion')x.depth=20;break;case 'mesh':x.vertices=[[0,0,0],[100,0,0],[0,100,0]];x.faces=[[0,1,2]];break;case 'group':x.children=[];break;}return x;}
export function ensurePointIDs(doc,kind){if(kind!=='ag3')return doc;for(const {item:x} of flatItems(doc,kind)){
 const used=new Set([...(Array.isArray(x.pointIds)?x.pointIds:[]),...(Array.isArray(x.vertexIds)?x.vertexIds:[]),...(x.holePointIds||[]).flat()]);
 function generate(list,prefix){return list.map((_,i)=>{let n=i+1,id;do{id=`${prefix}_${String(n++).padStart(3,'0')}`;}while(used.has(id));used.add(id);return id;});}
 if(['line','polyline','polygon','extrusion'].includes(x.type)&&!x.pointIds)x.pointIds=generate(x.points,'p');if(x.type==='mesh'&&!x.vertexIds)x.vertexIds=generate(x.vertices,'v');
 if(x.type==='extrusion'&&x.holes&&!x.holePointIds)x.holePointIds=x.holes.map((h,i)=>generate(h,`h_${String(i+1).padStart(3,'0')}_p`));
 }return doc;}
// Resolve unique files once, with cycle, depth and expansion limits. References are project-root-relative.
export async function resolveScene(root,kind,rootPath,read){const cache=new Map();let expanded=0;async function walk(doc,k,stack){validate(doc,k);if(stack.length>12)fail('Assembly nesting too deep.');if(k==='ag3'){expanded+=flatItems(doc,k).length;if(expanded>4000)fail('Scene exceeds 4000 expanded entries.');return {doc,kind:k,children:[]};}const children=[];for(const instance of doc.instances){if(++expanded>4000)fail('Scene exceeds 4000 expanded entries.');const f=instance.file;if(stack.includes(f))fail('Circular assembly reference: '+[...stack,f].join(' → '));if(!cache.has(f)){if(cache.size>=200)fail('Assembly references too many files.');cache.set(f,Promise.resolve(read(f)));}const child=await cache.get(f);children.push({instance,model:await walk(child,ext(f),[...stack,f])});}return {doc,kind:k,children};}return walk(root,kind,rootPath?[rootPath]:[]);}
