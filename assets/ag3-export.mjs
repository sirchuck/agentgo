// Phase 4: export detached AG3 design scenes with the pinned upstream exporters.
// AG3/AGA/AGR JSON remains the editable source. No viewport helpers or source writes.
import * as T from './ag3-three/three.module.min.js';
import {buildDesignScene,disposeDesignScene} from './ag3-renderer.mjs?v=526';
import {baseValue,evaluateAnimation,jointPose,sampleTrack,targetKey,eulerQuaternion,checkAnimationTargets} from './ag3-animation.mjs?v=526';
const scales={mm:1,cm:.1,m:.001,in:1/25.4};
const gltfFormat=f=>f==='glb'||f==='gltf';
const maxKeys=100000,deg=Math.PI/180;
const cleanName=s=>String(s||'Model').replace(/[\x00-\x1f\x7f]/g,'_').slice(0,200);
function safeFile(s){return cleanName(s).replace(/[^a-zA-Z0-9._-]+/g,'_').replace(/^[.]+|[. ]+$/g,'').slice(0,100)||'Model';}
function selectOnly(root,node){if(!node)throw Error('Selected object is no longer available.');for(let n=node;n!==root;){const p=n.parent;if(!p)throw Error('Invalid selected object.');for(const child of [...p.children])if(child!==n){p.remove(child);disposeDesignScene(child);}n=p;}}
function removeLines(root){let count=0;const lines=[];root.traverse(n=>{if(n.isLine)lines.push(n);});for(const n of lines){n.removeFromParent();disposeDesignScene(n);count++;}return count;}
function addVertexColors(root){root.traverse(n=>{if(!n.isMesh)return;const geo=n.geometry,count=geo.getAttribute('position').count,col=n.material.color||new T.Color(0xffffff),values=new Float32Array(count*3);for(let i=0;i<count;i++)col.toArray(values,i*3);geo.setAttribute('color',new T.BufferAttribute(values,3));});}
function applyPose(nodes,poses){for(const [key,p] of poses){const node=nodes.get(key);if(!node)throw Error('Missing animation node '+key);node.position.set(...p.position);node.quaternion.set(...p.quaternion);}}
// Split angular intervals so quaternion interpolation cannot lose revolutions.
// Single-axis hinge motion uses a real pivot hierarchy; general Euler interpolation
// is sampled at <=5 degrees of total component travel per interval.
function timesFor(track,duration,angularStep=0){const frames=track.keyframes,step=track.interpolation==='step';const times=[];function push(t){if(times.length&&t===times.at(-1))return;if(times.length&&Math.fround(t)<=Math.fround(times.at(-1)))throw Error('Animation keyframes are too close for glTF float32 time precision.');if(times.length>=maxKeys)throw Error('Animation is too dense for export; reduce rotation travel or keyframes.');times.push(t);}
 push(0);push(frames[0].time);for(let i=1;i<frames.length;i++){const a=frames[i-1],b=frames[i];let segments=1;if(!step&&angularStep){const d=Array.isArray(a.value)?a.value.reduce((n,v,j)=>n+Math.abs(v-b.value[j]),0):Math.abs(b.value-a.value);segments=Math.max(1,Math.ceil(d/angularStep));}if(segments>maxKeys-times.length)throw Error('Animation is too dense for export; reduce rotation travel or keyframes.');for(let j=1;j<segments;j++)push(a.time+(b.time-a.time)*j/segments);push(b.time);}push(duration);return times;}
function quaternionValues(times,fn){const result=[];let prev=null;for(const t of times){const q=new T.Quaternion().fromArray(fn(t)).normalize();if(prev&&prev.dot(q)<0)q.set(-q.x,-q.y,-q.z,-q.w);result.push(...q.toArray());prev=q;}return result;}
export function makeAnimationClip(root,nodes,doc,targets){checkAnimationTargets(doc,targets);const tracks=[];let total=0;
 for(const tr of doc.tracks){const key=targetKey(tr.target),node=nodes.get(key),x=targets.get(key)?.item;if(!node||!x)throw Error('Missing animation target '+key);const interp=tr.interpolation==='step'?T.InterpolateDiscrete:T.InterpolateLinear,step=tr.channel==='rotation'?5:tr.channel==='joint'&&x.joint.type==='hinge'?90:0;const times=timesFor(tr,doc.duration,step);total+=times.length;if(total>maxKeys)throw Error('Animation exceeds 100,000 export keyframes. Reduce the number of tracks or rotation travel.');
  if(tr.channel==='position'||(tr.channel==='joint'&&x.joint.type==='slider')){const values=times.flatMap(t=>tr.channel==='position'?sampleTrack(tr,t):jointPose(x,sampleTrack(tr,t)).position);node.position.fromArray(values);tracks.push(new T.VectorKeyframeTrack(node.uuid+'.position',times,values,interp));}
  else if(tr.channel==='rotation'){const values=quaternionValues(times,t=>eulerQuaternion(sampleTrack(tr,t)));node.quaternion.fromArray(values);tracks.push(new T.QuaternionKeyframeTrack(node.uuid+'.quaternion',times,values,interp));}
  else { // Hinge: parent-local rest frame -> pivot -> rotated design offset.
   const parent=node.parent;if(!parent)throw Error('Invalid hinge node');const rest=new T.Group(),pivot=new T.Group();rest.name=cleanName(node.name)+'_rest';pivot.name=cleanName(node.name)+'_hinge';rest.position.copy(node.position);rest.quaternion.copy(node.quaternion);pivot.position.fromArray(x.joint.pivot);parent.add(rest);rest.add(pivot);pivot.add(node);node.position.fromArray(x.joint.pivot).negate();node.quaternion.identity();const axis=new T.Vector3(...x.joint.axis).normalize();const values=quaternionValues(times,t=>new T.Quaternion().setFromAxisAngle(axis,sampleTrack(tr,t)*deg).toArray());pivot.quaternion.fromArray(values);tracks.push(new T.QuaternionKeyframeTrack(pivot.uuid+'.quaternion',times,values,interp));
  }
 }
 root.updateMatrixWorld(true);return tracks.length?new T.AnimationClip(cleanName(doc.name),doc.duration,tracks):null;
}
export async function exportDesign(model,{format='glb',unit='mm',selected='',animation=null,targets=null,time=0,animate=false}={}){
 if(!['stl','obj','ply','glb','gltf'].includes(format))throw Error('Unsupported export format.');if(!Object.hasOwn(scales,unit))throw Error('Unsupported export units.');if(animation&&selected)throw Error('Animation exports use the complete target design.');
 const {root,objects,animationNodes}=buildDesignScene(model);const scene=new T.Scene();scene.name=cleanName(model.doc.name);scene.add(root);const warnings=[];try{
  if(selected)selectOnly(root,objects.get(selected));
  root.traverse(n=>{n.name=cleanName(n.name);});root.scale.setScalar(gltfFormat(format)?scales.m:scales[unit]);
  const animations=[];if(animation){if(animate&&gltfFormat(format)){const clip=makeAnimationClip(root,animationNodes,animation,targets);if(clip)animations.push(clip);else warnings.push('No animation tracks; exported static geometry.');if(animation.tracks.some(t=>t.channel==='rotation'&&t.interpolation!=='step'))warnings.push('Euler rotations use sampled quaternion keys.');}else{applyPose(animationNodes,evaluateAnimation(animation,targets,Math.max(0,Math.min(animation.duration,time))));warnings.push('Static timeline pose.');}}
  if(format==='stl'||format==='ply'){const omitted=removeLines(root);if(omitted)warnings.push(`${omitted} line object${omitted===1?'':'s'} omitted (format exports surfaces).`);}
  let meshes=0,lines=0,vertices=0;root.traverse(n=>{if(n.isMesh||n.isLine){if(n.isMesh)meshes++;else lines++;vertices+=n.geometry.getAttribute('position')?.count||0;}});if(!meshes&&!lines)throw Error('No compatible geometry to export. Add surface geometry for STL/PLY or use OBJ/GLB for lines.');if(vertices>5000000)throw Error('Export exceeds 5 million vertices. Export smaller selections or assemblies.');
  scene.updateMatrixWorld(true);let data,mime='application/octet-stream';
  switch(format){
   case 'stl':{const {STLExporter}=await import('./ag3-three/STLExporter.js');data=new STLExporter().parse(scene,{binary:true});break;}
   case 'obj':{const {OBJExporter}=await import('./ag3-three/OBJExporter.js');data=new OBJExporter().parse(scene);mime='text/plain';break;}
   case 'ply':{const {PLYExporter}=await import('./ag3-three/PLYExporter.js');addVertexColors(root);data=new PLYExporter().parse(scene,null,{binary:true,littleEndian:true});break;}
   default:{const {GLTFExporter}=await import('./ag3-three/GLTFExporter.js');const output=await new GLTFExporter().parseAsync(scene,{binary:format==='glb',animations,onlyVisible:false,trs:true});data=format==='gltf'?JSON.stringify(output,null,2):output;mime=format==='gltf'?'model/gltf+json':'model/gltf-binary';}
  }
  if(data==null||data.byteLength===0||data.length===0)throw Error('Exporter returned no geometry.');return {data,mime,unit:gltfFormat(format)?'m':unit,warnings};
 }finally{disposeDesignScene(root);}
}
export function downloadExport(output,name,format,selectedName=''){const base=safeFile(name)+(selectedName?'_'+safeFile(selectedName):'')+(gltfFormat(format)?'':'_'+output.unit);const filename=base+'.'+format,blob=new Blob([output.data],{type:output.mime}),url=URL.createObjectURL(blob),a=document.createElement('a');a.href=url;a.download=filename;a.style.display='none';document.body.append(a);try{a.click();}finally{a.remove();setTimeout(()=>URL.revokeObjectURL(url),60000);}return filename;}
