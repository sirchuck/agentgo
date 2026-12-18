// Renderer-independent AGR v1. Positions are mm; rotations are XYZ Euler degrees.
// Target paths: zero or more assembly instance IDs, followed by an object ID if needed.
const fail=m=>{throw Error(m)};
const num=n=>typeof n==='number'&&Number.isFinite(n)&&Math.abs(n)<=1e9;
const vec=v=>Array.isArray(v)&&v.length===3&&v.every(num);
const id=v=>typeof v==='string'&&!!v.trim()&&v.length<=200;
const own=(v,k)=>Object.hasOwn(v,k);
export const channels=['position','rotation','joint'];
export const targetKey=p=>JSON.stringify(p);
export function validateJoint(j,label='Joint'){
 if(!j||typeof j!=='object'||Array.isArray(j)||!['hinge','slider'].includes(j.type)||!vec(j.axis)||Math.hypot(...j.axis)<1e-9||!num(j.min)||!num(j.max)||j.min>0||j.max<0||j.min>=j.max)fail(`${label}: use hinge/slider, nonzero axis and limits enclosing zero`);
 if(j.type==='hinge'&&!vec(j.pivot))fail(`${label}: hinge pivot must be XYZ`);
 if(j.pivot!==undefined&&!vec(j.pivot))fail(`${label}: invalid pivot`);
 if(j.name!==undefined&&typeof j.name!=='string')fail(`${label}: invalid name`);
 return j;
}
export function defaultJoint(type){return {type,name:type==='hinge'?'Hinge':'Slider',axis:[0,1,0],...(type==='hinge'?{pivot:[0,0,0]}:{}),min:type==='hinge'?-90:0,max:type==='hinge'?90:100};}
export function validateAnimation(doc,validPath,ext){
 if(!doc||doc.version!==1||doc.units!=='mm'||typeof doc.name!=='string'||!doc.name.trim())fail('Expected version 1, name and mm units.');
 if(!validPath(doc.target)||!['ag3','aga'].includes(ext(doc.target)))fail('Animation target must be a project-relative AG3 or AGA file.');
 if(!num(doc.duration)||doc.duration<=0||doc.duration>86400)fail('Duration must be greater than zero and at most 86400 seconds.');
 if(doc.loop!==undefined&&typeof doc.loop!=='boolean')fail('Invalid loop setting.');
 if(!Array.isArray(doc.tracks)||doc.tracks.length>500)fail('Expected tracks array (maximum 500).');
 const ids=new Set(),used=new Map();let total=0;
 for(const t of doc.tracks){
  if(!t||!id(t.id)||ids.has(t.id))fail('Missing or duplicate track ID.');ids.add(t.id);
  if(t.name!==undefined&&typeof t.name!=='string')fail(`${t.id}: invalid name`);
  if(!Array.isArray(t.target)||!t.target.length||t.target.length>14||!t.target.every(id)||!channels.includes(t.channel))fail(`${t.id}: invalid target or channel`);
  const k=targetKey(t.target),set=used.get(k)||new Set();if(set.has(t.channel)||set.has('joint')||(t.channel==='joint'&&set.size))fail(`${t.id}: conflicting tracks for the same target`);set.add(t.channel);used.set(k,set);
  if(t.interpolation!==undefined&&!['linear','step'].includes(t.interpolation))fail(`${t.id}: invalid interpolation`);
  if(!Array.isArray(t.keyframes)||!t.keyframes.length||t.keyframes.length>2000)fail(`${t.id}: expected 1–2000 keyframes`);
  let prev=-1;for(const f of t.keyframes){if(!f||!num(f.time)||f.time<0||f.time>doc.duration||f.time<=prev||!(t.channel==='joint'?num(f.value):vec(f.value)))fail(`${t.id}: keyframes must be strictly time-ordered and within duration, with valid values`);prev=f.time;if(++total>10000)fail('Maximum 10000 animation keyframes.');}
 }
 return doc;
}
// Every object ID is unique within its AG3 file, including objects inside groups.
// Assembly instance paths distinguish repeated copies of a shared part.
export function animationTargets(scene){const out=new Map();function add(x,p,label){out.set(targetKey(p),{path:p,item:x,label});}function walk(m,prefix,names){if(m.kind==='ag3'){function objects(list,parents){for(const x of list){const n=[...parents,x.name||x.id];add(x,[...prefix,x.id],n.join(' / '));if(x.type==='group')objects(x.children,n);}}objects(m.doc.objects,names);}else for(const {instance:x,model:child} of m.children){const p=[...prefix,x.id],n=[...names,x.name||x.id];add(x,p,n.join(' / '));walk(child,p,n);}}walk(scene,[],[]);return out;}
export function checkAnimationTargets(doc,targets){for(const t of doc.tracks){const x=targets.get(targetKey(t.target))?.item;if(!x)fail(`${t.id}: missing target ${t.target.join(' / ')}`);if(t.channel==='joint'){if(!x.joint)fail(`${t.id}: target has no joint`);validateJoint(x.joint,t.id);if(t.keyframes.some(f=>f.value<x.joint.min||f.value>x.joint.max))fail(`${t.id}: joint keyframe outside limits`);}}return doc;}
export function sampleTrack(track,time){const frames=track.keyframes;if(time<=frames[0].time)return cloneValue(frames[0].value);const end=frames.at(-1);if(time>=end.time)return cloneValue(end.value);let lo=0,hi=frames.length-1;while(hi-lo>1){const m=(lo+hi)>>1;if(frames[m].time<=time)lo=m;else hi=m;}const a=frames[lo],b=frames[hi];if(track.interpolation==='step')return cloneValue(a.value);const u=(time-a.time)/(b.time-a.time);return Array.isArray(a.value)?a.value.map((v,i)=>v+(b.value[i]-v)*u):a.value+(b.value-a.value)*u;}
const cloneValue=v=>Array.isArray(v)?[...v]:v;
export function baseValue(x,channel){return channel==='joint'?0:[...(x[channel]||[0,0,0])];}
export function putKeyframe(track,time,value){const existing=track.keyframes.findIndex(f=>f.time===time);if(existing>=0)track.keyframes[existing].value=cloneValue(value);else{track.keyframes.push({time,value:cloneValue(value)});track.keyframes.sort((a,b)=>a.time-b.time);}}
// Quaternion math mirrors Three.js XYZ Euler convention. Joint axes/pivots are object-local at rest.
const deg=Math.PI/180;
export function eulerQuaternion(v){const [x,y,z]=v.map(n=>n*deg/2),a=Math.cos(x),b=Math.cos(y),c=Math.cos(z),d=Math.sin(x),e=Math.sin(y),f=Math.sin(z);return [d*b*c+a*e*f,a*e*c-d*b*f,a*b*f+d*e*c,a*b*c-d*e*f];}
const qmul=(a,b)=>[a[3]*b[0]+a[0]*b[3]+a[1]*b[2]-a[2]*b[1],a[3]*b[1]-a[0]*b[2]+a[1]*b[3]+a[2]*b[0],a[3]*b[2]+a[0]*b[1]-a[1]*b[0]+a[2]*b[3],a[3]*b[3]-a[0]*b[0]-a[1]*b[1]-a[2]*b[2]];
export function rotateVector(q,v){return qmul(qmul(q,[...v,0]),[-q[0],-q[1],-q[2],q[3]]).slice(0,3);}
export function jointPose(x,value){const j=x.joint,p=baseValue(x,'position'),q=eulerQuaternion(baseValue(x,'rotation')),l=Math.hypot(...j.axis),axis=j.axis.map(n=>n/l);if(j.type==='slider'){const d=rotateVector(q,axis.map(n=>n*value));return {position:p.map((v,i)=>v+d[i]),quaternion:q};}const angle=value*deg/2,delta=[...axis.map(n=>n*Math.sin(angle)),Math.cos(angle)],rotated=rotateVector(delta,j.pivot),offset=rotateVector(q,j.pivot.map((v,i)=>v-rotated[i]));return {position:p.map((v,i)=>v+offset[i]),quaternion:qmul(q,delta)};}
export function evaluateAnimation(doc,targets,time){const poses=new Map();for(const t of doc.tracks){const key=targetKey(t.target),x=targets.get(key).item,value=sampleTrack(t,time);if(t.channel==='joint'){poses.set(key,jointPose(x,value));continue;}const pose=poses.get(key)||{position:baseValue(x,'position'),quaternion:eulerQuaternion(baseValue(x,'rotation'))};if(t.channel==='position')pose.position=value;else pose.quaternion=eulerQuaternion(value);poses.set(key,pose);}return poses;}
