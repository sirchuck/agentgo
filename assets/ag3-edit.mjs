// Phase 2 geometry editing. Operates on the design JSON, not on tessellated render meshes.
import {copy,ensurePointIDs,flatItems} from './ag3-model.mjs?v=526';
export const finite = v => typeof v==='number' && Number.isFinite(v) && Math.abs(v)<=1e9;
export const pointEditable = x => !!x && (x.type==='mesh'?Array.isArray(x.vertices):['line','polyline','polygon','extrusion'].includes(x.type)&&Array.isArray(x.points));
const own=(o,k)=>o&&Object.hasOwn(o,k)?o[k]:undefined;
export function freshID(prefix,used=new Set()) {
 let id; do {id=prefix+'_'+Array.from(crypto.getRandomValues(new Uint32Array(2)),x=>x.toString(16).padStart(8,'0')).join('');} while(used.has(id));return id;
}
// IDs and labels stay with the design vertex, including when a profile edge is split.
export function pointRefs(x) {
 if(!pointEditable(x))return [];
 const list=[];
 function ring(values,ids,ring,prefix,planar){
  values.forEach((v,index)=>{const id=ids?.[index]||`${prefix}_${String(index+1).padStart(3,'0')}`;
   list.push({id,index,ring,planar,value:[...v],position:planar?[v[0],v[1],x.type==='extrusion'?x.depth/2:0]:[...v],name:own(x.pointNames,id)||id});});
 }
 if(x.type==='mesh')ring(x.vertices,x.vertexIds,'mesh','v',false);
 else {const planar=x.type==='polygon'||x.type==='extrusion';ring(x.points,x.pointIds,'outer','p',planar);if(x.type==='extrusion')for(let i=0;i<(x.holes||[]).length;i++)ring(x.holes[i],x.holePointIds?.[i],i,`h_${String(i+1).padStart(3,'0')}_p`,true);}
 return list;
}
function arrays(x,ref){return ref.ring==='mesh'?[x.vertices,x.vertexIds]:ref.ring==='outer'?[x.points,x.pointIds]:[x.holes[ref.ring],x.holePointIds[ref.ring]];}
export function namedPoint(x,id,name){if(!pointRefs(x).some(p=>p.id===id))throw Error('Point no longer exists.');x.pointNames=Object.fromEntries([...Object.entries(x.pointNames||{}).filter(([k])=>k!==id),...(name.trim()?[[id,name.trim()]]:[])]);}
export function quantize(v,step){if(!finite(v)||!finite(step)||step<=0)throw Error('Invalid snap value.');const n=Math.round(v/step)*step;return Number(n.toPrecision(14))||0;}
// Drag deltas expressed in object-local coordinates (points) or parent-local (translations).
export function dragValue(original,delta,axis='free',step=0){return original.map((v,i)=>axis!=='free'&&axis!=='xyz'[i]?v:step?quantize(v+delta[i],step):v+delta[i]);}
const same=(a,b)=>a.every((v,i)=>v===b[i]);
const cross=(a,b,c)=>(b[0]-a[0])*(c[1]-a[1])-(b[1]-a[1])*(c[0]-a[0]);
function overlaps(a,b,c,d){return Math.max(Math.min(a[0],b[0]),Math.min(c[0],d[0]))<=Math.min(Math.max(a[0],b[0]),Math.max(c[0],d[0]))&&Math.max(Math.min(a[1],b[1]),Math.min(c[1],d[1]))<=Math.min(Math.max(a[1],b[1]),Math.max(c[1],d[1]));}
function intersects(a,b,c,d){if(!overlaps(a,b,c,d))return false;const p=Math.sign(cross(a,b,c)),q=Math.sign(cross(a,b,d)),r=Math.sign(cross(c,d,a)),s=Math.sign(cross(c,d,b));return p*q<=0&&r*s<=0;}
function inside(p,ring){let hit=false;for(let i=0,j=ring.length-1;i<ring.length;j=i++){const a=ring[i],b=ring[j];if(cross(a,b,p)===0&&overlaps(a,b,p,p))return false;if((a[1]>p[1])!==(b[1]>p[1])&&p[0]<(b[0]-a[0])*(p[1]-a[1])/(b[1]-a[1])+a[0])hit=!hit;}return hit;}
// A bounded simple-profile check for interactive changes. Not an engineering/CAD kernel.
export function checkEditableShape(x){
 if(x.type==='line'||x.type==='polyline'){for(let i=1;i<x.points.length;i++)if(same(x.points[i-1],x.points[i]))throw Error('Adjacent line points must be different.');return;}
 if(x.type==='mesh'){for(const [i,j,k] of x.faces){const a=x.vertices[i],b=x.vertices[j],c=x.vertices[k];const u=b.map((v,n)=>v-a[n]),v=c.map((v,n)=>v-a[n]);const n=[u[1]*v[2]-u[2]*v[1],u[2]*v[0]-u[0]*v[2],u[0]*v[1]-u[1]*v[0]];if(!n.some(t=>t!==0))throw Error('Edit would collapse a mesh triangle.');}return;}
 if(!['polygon','extrusion'].includes(x.type))return;
 const rings=[x.points,...(x.type==='extrusion'?x.holes||[]:[])];const count=rings.reduce((n,p)=>n+p.length,0);if(count>2000)throw Error('Interactive profile validation supports up to 2000 points. Edit complex geometry in JSON.');
 for(const ring of rings){let area=0;for(let i=0;i<ring.length;i++){const a=ring[i],b=ring[(i+1)%ring.length];if(same(a,b))throw Error('Adjacent profile points must be different.');const prev=ring[(i+ring.length-1)%ring.length];if(cross(prev,a,b)===0&&(prev[0]-a[0])*(b[0]-a[0])+(prev[1]-a[1])*(b[1]-a[1])>0)throw Error('Adjacent profile edges cannot overlap.');area+=a[0]*b[1]-b[0]*a[1];for(let j=i+2;j<ring.length;j++){if(i===0&&j===ring.length-1)continue;if(intersects(a,b,ring[j],ring[(j+1)%ring.length]))throw Error('Profile edges cannot cross or touch.');}}
 if(Math.abs(area)<1e-12)throw Error('Profile has zero area.');}
 for(let i=1;i<rings.length;i++){if(!inside(rings[i][0],rings[0]))throw Error('Holes must remain inside the outer profile.');for(let j=0;j<i;j++){if(j>0&&(inside(rings[i][0],rings[j])||inside(rings[j][0],rings[i])))throw Error('Profile holes cannot overlap or contain each other.');for(let a=0;a<rings[i].length;a++)for(let b=0;b<rings[j].length;b++)if(intersects(rings[i][a],rings[i][(a+1)%rings[i].length],rings[j][b],rings[j][(b+1)%rings[j].length]))throw Error('Hole edges cannot cross or touch other boundaries.');}}
}
export function setPoint(x,id,value,{check=true}={}){
 const ref=pointRefs(x).find(p=>p.id===id);if(!ref||value.length!==ref.value.length||!value.every(finite))throw Error('Invalid point coordinates.');const [pts]=arrays(x,ref);const before=pts[ref.index];pts[ref.index]=[...value];try{if(check)checkEditableShape(x);}catch(e){pts[ref.index]=before;throw e;}return x;
}
export function insertPoint(x,id){const ref=pointRefs(x).find(p=>p.id===id);if(!ref||ref.ring==='mesh')throw Error('Use triangle topology editing for mesh vertices.');const [pts,ids]=arrays(x,ref);if(!ids||pts.length>=10000)throw Error('Cannot insert another point.');const i=!ref.planar&&ref.index===pts.length-1?ref.index-1:ref.index,j=(i+1)%pts.length;const p=pts[i].map((v,k)=>(v+pts[j][k])/2);const key=freshID('p',new Set(pointRefs(x).map(r=>r.id)));pts.splice(i+1,0,p);ids.splice(i+1,0,key);return key;}
export function deletePoint(x,id){const ref=pointRefs(x).find(p=>p.id===id);if(!ref||ref.ring==='mesh')throw Error('Mesh vertex removal requires editing triangle topology.');const [pts,ids]=arrays(x,ref);if(pts.length<=(ref.planar?3:2))throw Error('This shape requires more points.');pts.splice(ref.index,1);ids.splice(ref.index,1);if(x.pointNames&&Object.hasOwn(x.pointNames,id))delete x.pointNames[id];checkEditableShape(x);return ids[Math.min(ref.index,ids.length-1)];}
export function duplicateItem(doc,kind,id){const rows=flatItems(doc,kind),row=rows.find(e=>e.item.id===id);if(!row)throw Error('Select an object or instance.');const used=new Set(rows.map(e=>e.item.id)),clone=copy(row.item);function rekey(x){x.id=freshID(kind==='aga'?'instance':'obj',used);used.add(x.id);if(x.type==='group')x.children.forEach(rekey);}rekey(clone);clone.name=(clone.name||row.item.id)+' copy';row.list.splice(row.list.indexOf(row.item)+1,0,clone);ensurePointIDs(doc,kind);return clone.id;}
