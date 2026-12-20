/* In-page stand-in for the Letterbox server, so the real UI runs with demo data in the browser. */
(()=>{
const S=window.__SNAP__;let nextId=100;
const NOW=()=>new Date().toISOString().slice(0,19);
const docs=S.docs;let lastBackup=S.last_backup,rules=S.rules,events=S.events,nextRule=10;
const norm=s=>(s||'').toLowerCase();
const corr=d=>d.correspondent||null;
function assess(d){
  if(d.physical==='shredded')return{verdict:'shredded',steps:{scanned:true},reasons:[]};
  const steps={scanned:true,verified:!!d.verified_at,backed_up:!!d.backed_up,original_not_needed:d.retention.original==='ok'};
  const reasons=[];
  if(!steps.verified)reasons.push('Check the scan: every page present and readable.');
  if(!steps.backed_up)reasons.push('Make a backup that includes this document.');
  if(d.retention.original==='keep')return{verdict:'keep',steps,reasons:['Keep the paper original.']};
  if(d.retention.original==='check'){steps.original_not_needed=!!d.force_ok;if(!d.force_ok)reasons.push('Confirm the original has no legal value.')}
  return{verdict:reasons.length?'pending':'ready',steps,reasons}}
function refresh(d){d.shred=assess(d);return d}
docs.forEach(refresh);
const brief=d=>({id:d.id,title:d.title,doc_date:d.doc_date,doc_type:d.doc_type,tax_year:d.tax_year,amount:d.amount,due_date:d.due_date,added:d.added,
  reviewed:d.reviewed,review_on:d.review_on||null,archived:d.archived?1:0,physical:d.physical,verified_at:d.verified_at,pages:d.pages,mirror_path:null,correspondent:corr(d),tags:d.tags,has_thumb:true,shred_verdict:d.shred.verdict});
const count=(arr,f)=>{const m={};arr.forEach(d=>{const k=f(d);if(k)(Array.isArray(k)?k:[k]).forEach(x=>m[x]=(m[x]||0)+1)});return Object.entries(m).map(([name,n])=>({name,n})).sort((a,b)=>b.n-a.n||a.name.localeCompare(b.name))};
function meta(){return{...S.meta,types:count(docs,d=>d.doc_type),correspondents:count(docs,corr),tags:count(docs,d=>d.tags),
  tax_years:count(docs,d=>d.tax_year).sort((a,b)=>b.name.localeCompare(a.name)),last_backup:lastBackup,
  revisit:{due:docs.filter(d=>!d.archived&&d.review_on&&d.review_on<=new Date().toISOString().slice(0,10)).length,archived:docs.filter(d=>d.archived).length},
  totals:{docs:docs.length,inbox:docs.filter(d=>!d.reviewed&&!d.archived).length,shredded:docs.filter(d=>d.physical==='shredded').length,paper_left:docs.filter(d=>d.physical!=='shredded'&&d.physical!=='keeping').length}}}
function log(d,a,detail){events.unshift({ts:NOW(),document_id:d&&d.id,title:d?d.title:'',action:a,detail:detail||''})}
function find(id){const d=docs.find(x=>x.id==id);if(!d)throw new Err(404,'Document not found');return d}
class Err extends Error{constructor(s,m,detail){super(m);this.s=s;this.detail=detail||m}}
const full=d=>({...d,reviewed:d.reviewed?1:0})
function list(p){
  let r=docs.slice();const q=norm(p.get('q')),toks=q.split(/\s+/).filter(Boolean);
  if(p.get('type'))r=r.filter(d=>d.doc_type===p.get('type'));
  if(p.get('correspondent'))r=r.filter(d=>norm(corr(d))===norm(p.get('correspondent')));
  if(p.get('tag'))r=r.filter(d=>d.tags.some(t=>norm(t)===norm(p.get('tag'))));
  if(p.get('tax_year'))r=r.filter(d=>d.tax_year===p.get('tax_year'));
  if(p.get('reviewed')==='false')r=r.filter(d=>!d.reviewed);
  r=r.filter(d=>p.get('archived')==='true'?d.archived:!d.archived);
  if(p.get('revisit')==='due')r=r.filter(d=>d.review_on&&d.review_on<=new Date().toISOString().slice(0,10));
  if(p.get('revisit')==='set')r=r.filter(d=>d.review_on);
  let snip={};
  if(toks.length){r=r.filter(d=>{const hay=norm(d.title+' '+corr(d)+' '+d.doc_type+' '+d.tags.join(' ')+' '+d.content);return toks.every(t=>hay.includes(t))});
    r.forEach(d=>{const c=d.content,i=norm(c).indexOf(toks[0]);if(i>=0){const a=Math.max(0,i-40),e=Math.min(c.length,i+toks[0].length+60);
      snip[d.id]=(a?'…':'')+c.slice(a,i)+'\x01'+c.slice(i,i+toks[0].length)+'\x02'+c.slice(i+toks[0].length,e).replace(/\n/g,' ')+'…'}})}
  r.sort((a,b)=>(b.doc_date||b.added).localeCompare(a.doc_date||a.added));
  return{total:r.length,items:r.map(d=>({...brief(d),snippet:snip[d.id]||null}))}}
function suggest(q){q=norm(q.trim());if(q.length<2)return{senders:[],tags:[],types:[],docs:[]};
  const u=a=>[...new Set(a)];
  return{senders:u(docs.map(corr).filter(x=>x&&norm(x).includes(q))).slice(0,4),tags:u(docs.flatMap(d=>d.tags).filter(x=>norm(x).includes(q))).slice(0,4),
    types:S.meta.all_types.filter(t=>norm(t).includes(q)).slice(0,3),docs:docs.filter(d=>norm(d.title).includes(q)).slice(0,4).map(d=>({id:d.id,title:d.title}))}}
function setTags(d,tags){d.tags=[...new Set(tags.map(t=>t.trim()).filter(Boolean))]}
function patch(d,b){
  ['title','doc_type','amount','reference','notes','tax_year','doc_date','due_date'].forEach(k=>{if(k in b)d[k]=b[k]===''?null:b[k]});
  if('correspondent' in b)d.correspondent=(b.correspondent||'').trim()||null;
  if('tags' in b)setTags(d,b.tags||[]);
  if('reviewed' in b)d.reviewed=b.reviewed?1:0;
  if('review_on' in b){if(b.review_on&&!/^\d{4}-\d\d-\d\d$/.test(b.review_on))throw new Err(422,'Bad date');d.review_on=b.review_on||null}
  if('archived' in b){d.archived=b.archived?1:0;if(b.archived&&!('review_on' in b))d.review_on=null;log(d,b.archived?'archived':'unarchived')}
  if('verified' in b){d.verified_at=b.verified?NOW():null;log(d,b.verified?'verified':'unverified')}
  if(b.physical==='shredded'){refresh(d);const a=d.shred;if(a.verdict!=='ready'&&!b.force)throw new Err(409,'Not safe to shred yet',{message:'Not safe to shred yet',reasons:a.reasons});
    d.physical='shredded';log(d,'paper shredded','all checks passed')}
  else if(b.physical)d.physical=b.physical;
  if(b.force)d.force_ok=true;
  refresh(d);return full(d)}
function bulk(b){let done=0;const skipped=[];
  b.ids.forEach(id=>{const d=docs.find(x=>x.id===id);if(!d)return;refresh(d);
    if(b.shredded){if(d.shred.verdict!=='ready'){skipped.push({id,title:d.title,why:d.shred.reasons[0]||d.shred.verdict});return}d.physical='shredded';log(d,'paper shredded','bulk: all checks passed')}
    if(b.reviewed!=null)d.reviewed=b.reviewed?1:0;
    (b.add_tags||[]).forEach(t=>setTags(d,[...d.tags,t]));(b.remove_tags||[]).forEach(t=>d.tags=d.tags.filter(x=>norm(x)!==norm(t)));
    refresh(d);done++});
  return{done,skipped}}
const wordRe=n=>new RegExp('(?<!\\w)'+n.replace(/[.*+?^${}()|[\]\\]/g,'\\$&')+'(?!\\w)','i');
function suggestRule(d){const n=(d.correspondent||'').trim();if(n.length<3||!wordRe(n).test(d.title+'\n'+d.content))return null;
  if(rules.some(r=>r.keywords.split(/[,\n]/).some(k=>norm(k.trim())===norm(n))))return null;
  return{keyword:n,correspondent:n,doc_type:d.doc_type==='Other'?'':d.doc_type,tags:d.tags.filter(t=>t!=='Sensitive').join(', '),also_matches:docs.filter(x=>x.id!==d.id&&wordRe(n).test(x.title+'\n'+x.content)).length}}
function ruleMatches(r){const ps=r.keywords.split(/[,\n]/).map(s=>s.trim()).filter(Boolean).map(wordRe);return docs.filter(d=>{const h=d.title+'\n'+d.content;return r.match_all?ps.every(p=>p.test(h)):ps.some(p=>p.test(h))})}
function applyRules(id,dry){const rs=id?rules.filter(r=>r.id==id):rules.filter(r=>r.enabled);let matched=new Set(),changed=0;const ex=[];
  rs.forEach(r=>ruleMatches(r).forEach(d=>{matched.add(d.id);const nt=(r.tags||'').split(',').map(s=>s.trim()).filter(t=>t&&!d.tags.includes(t));
    const sc=r.correspondent&&!d.correspondent,st=r.doc_type&&(d.doc_type==='Other');
    if(nt.length||sc||st){changed++;if(ex.length<8)ex.push(d.title);if(!dry){setTags(d,[...d.tags,...nt]);if(sc)d.correspondent=r.correspondent;if(st)d.doc_type=r.doc_type}}}));
  return{matched:matched.size,changed,examples:ex}}
const ID_TYPES=new Set(['Passport','Driving licence','Residence permit (BRP / eVisa)','ID / proof-of-age card','Passport / ID']);
function reminders(){const t=new Date();t.setHours(0,0,0,0);
  return docs.filter(d=>d.due_date&&!d.archived).map(d=>({id:d.id,title:d.title,due_date:d.due_date,doc_type:d.doc_type,amount:d.amount,correspondent:corr(d),days:Math.round((new Date(d.due_date+'T00:00:00')-t)/864e5)}))
    .map(r=>({...r,expiry:ID_TYPES.has(r.doc_type)})).filter(r=>r.days>=-30&&(r.days<=90||(r.expiry&&r.days<=183))).sort((a,b)=>a.due_date.localeCompare(b.due_date))}
function shredList(v){return{last_backup:lastBackup,items:docs.filter(d=>d.physical!=='shredded').map(d=>{refresh(d);return{id:d.id,title:d.title,doc_type:d.doc_type,doc_date:d.doc_date,physical:d.physical,verified_at:d.verified_at,shred:d.shred,retention:d.retention}}).filter(i=>!v||i.shred.verdict===v)}}
function addUpload(name){const id=nextId++;const stem=name.replace(/\.[^.]+$/,'');
  const d={id,title:stem,original_name:name,mime:'application/pdf',pages:1,added:NOW(),doc_date:null,due_date:null,tax_year:null,doc_type:'Other',amount:null,reference:'',notes:'',ocr_method:'demo',uk_meta:{},source:'demo',
    reviewed:0,physical:'unknown',physical_at:null,verified_at:null,correspondent:null,tags:[],has_thumb:true,retention:{years:1,original:'ok',basis:'Demo upload: in the real app the text is read and details filled in.',keep_until:null},content:'Demo upload '+name,backed_up:false};
  refresh(d);docs.push(d);log(d,'added','demo upload');return id}
const J=(o,s=200)=>new Response(JSON.stringify(o),{status:s,headers:{'Content-Type':'application/json'}});
const realFetch=window.fetch.bind(window);
window.fetch=async(url,opt={})=>{
  if(!String(url).startsWith('/api/'))return realFetch(url,opt);
  const u=new URL(url,'http://demo.local'),p=u.searchParams,m=(opt.method||'GET').toUpperCase(),body=opt.body&&typeof opt.body==='string'?JSON.parse(opt.body):{};
  try{let x;const path=u.pathname;
    if(path==='/api/meta')return J(meta());
    if(path==='/api/reminders')return J(reminders());
    if(path==='/api/shred')return J(shredList(p.get('verdict')||''));
    if(path==='/api/events')return J(events);
    if(path==='/api/suggest')return J(suggest(p.get('q')||''));
    if(path==='/api/backup'){lastBackup=NOW();docs.forEach(d=>{d.backed_up=true;refresh(d)});log(null,'backup','letterbox-backup-demo.zip');return J({name:'letterbox-backup-demo.zip'})}
    if(path==='/api/documents/bulk')return J(bulk(body));
    if(path==='/api/documents'&&m==='GET')return J(list(p));
    if(path==='/api/documents'&&m==='POST'){const ids=[];(opt.body.getAll?opt.body.getAll('files'):[]).forEach(f=>ids.push(addUpload(f.name||'Scan')));return J({results:ids.map(id=>({id,duplicate:false}))})}
    if(path==='/api/rules'&&m==='GET')return J(rules);
    if(path==='/api/rules'&&m==='POST'){const r={id:nextRule++,enabled:body.enabled?1:0,match_all:body.match_all?1:0,name:body.name,keywords:body.keywords,tags:body.tags||'',correspondent:body.correspondent||'',doc_type:body.doc_type||''};rules.push(r);return J(r)}
    if(path==='/api/rules/apply')return J(applyRules(+p.get('rule_id')||0,p.get('dry_run')!=='false'));
    if(x=path.match(/^\/api\/rules\/(\d+)$/)){const i=rules.findIndex(r=>r.id==x[1]);if(m==='DELETE'){rules.splice(i,1);return J({ok:true})}
      if(m==='PUT'){rules[i]={...rules[i],...body,enabled:body.enabled?1:0,match_all:body.match_all?1:0};return J(rules[i])}}
    if(x=path.match(/^\/api\/documents\/(\d+)(\/.*)?$/)){const d=find(x[1]);
      if(x[2]==='/suggest-rule')return J(suggestRule(d));
      if(x[2]==='/reanalyse')return J(full(d));
      if(m==='GET')return J(full(refresh(d)));
      if(m==='PATCH')return J(patch(d,body));
      if(m==='DELETE'){docs.splice(docs.indexOf(d),1);return J({ok:true})}}
    return J({detail:'Not available in the demo'},404)
  }catch(e){if(e instanceof Err)return J({detail:e.detail},e.s);throw e}};
/* images: thumbnails and previews come from the snapshot instead of the server */
const img=id=>S.thumbs[id]||'',prev=id=>S.previews[id]||S.thumbs[id]||'';
const SEL='img[src^="/api/documents/"],iframe[src^="/api/documents/"]';
function fix(root){
  const els=[...(root.matches&&root.matches(SEL)?[root]:[]),...(root.querySelectorAll?root.querySelectorAll(SEL):[])];
  els.forEach(el=>{
    const m=el.getAttribute('src').match(/^\/api\/documents\/(\d+)\/(thumb|file)/);if(!m)return;
    if(el.tagName==='IFRAME'){const i=document.createElement('img');i.src=prev(m[1]);i.alt='Scan preview';el.replaceWith(i)}
    else el.src=m[2]==='file'?prev(m[1]):img(m[1])})}
new MutationObserver(ms=>ms.forEach(m=>m.addedNodes.forEach(n=>n.nodeType===1&&fix(n))))
  .observe(document.documentElement,{childList:true,subtree:true});
})();
