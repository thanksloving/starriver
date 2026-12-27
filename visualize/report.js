// All workflow text enters the DOM through textContent.
const byId = id => document.getElementById(id);
const canvas = byId('canvas'), plane = byId('plane'), inspector = byId('inspector');
const small = matchMedia('(max-width:760px)');
const states = new Map([
  ['success', ['Success','✓']], ['failure', ['Failed','×']], ['blocked',['Blocked','Ⅱ']],
  ['running',['Running','▶']], ['skipped',['Skipped','↷']], ['interrupted',['Interrupted','!']],
  ['pending',['Pending','·']]
]);
const title = g => g.Name || (g === root ? 'Untitled workflow' : 'Child workflow');
const childTitle = g => g.Iteration ? 'Iteration ' + g.Iteration : title(g);
const parents = n => n.depends || [];
const children = n => n.Children || [];
const attempts = n => n.Attempts || [];
let graph = root, path = [], selected = null;
let zoom = 1, x = 0, y = 0, width = 1, height = 1;
let positions = new Map(), vertical = false, dragging = null;
let cardW = 214, between = 46, margin = 32;
const cardH = 108, gap = 72;
const nodeButtons = new Map(), rows = new Map(), links = [];

function el(tag, cls, text) {
  const element = document.createElement(tag);
  if (cls) element.className = cls;
  if (text !== undefined) element.textContent = text;
  return element;
}
function action(cls, label, click) {
  const b = el('button',cls,label);
  b.onclick = click;
  return b;
}
function paint(element,status) {
  element.style.setProperty('--status','var(--' + (states.has(status) ? status : 'pending') + ')');
  return element;
}
function statusLabel(status, cls = 'key') {
  const b = paint(el('span',cls),status);
  b.append(el('i','dot'), (states.get(status) || states.get('pending'))[0]);
  return b;
}
function time(ns) {
  if (!ns) return '—';
  const round = (x,unit) => Number(x.toFixed(x < 10 ? 2 : 1)) + ' ' + unit;
  if (ns < 1000) return ns + ' ns';
  if (ns < 1000000) return round(ns / 1000,'µs');
  if (ns < 1000000000) return round(ns / 1000000,'ms');
  if (ns < 60000000000) return round(ns / 1000000000,'s');
  return Math.floor(ns / 60000000000) + ' min ' + Math.floor(ns / 1000000000) % 60 + ' s';
}
function count(n,label) { return n + ' ' + label + (n === 1 ? '' : 's'); }
function summary() {
  byId('name').textContent = title(graph);
  byId('name').title = title(graph);
  byId('state').replaceChildren(statusLabel(graph.Sessions ? graph.Status : 'pending','badge'));
  if (!graph.Sessions) byId('state').firstChild.textContent = 'Plan';
  const crumb = byId('crumbs');
  crumb.replaceChildren();
  path.forEach((item,index) => {
    crumb.append(action('',title(item.graph),() => {
      path = path.slice(0,index);
      openGraph(item.graph,item.node);
    }), '›');
  });
  if (path.length) crumb.append(el('span','',childTitle(graph)));
  crumb.scrollLeft = crumb.scrollWidth;
  const edges = graph.Nodes.flatMap(parents);
  const stats = [count(graph.Nodes.length,'task'),count(edges.length,'edge')];
  if (graph.Sessions) stats.unshift(time(graph.Duration));
  if (graph.Sessions > 1) stats.push(count(graph.Sessions,'session'));
  byId('summary').replaceChildren(...stats.map(s=>el('span','',s)));
  const legend = byId('legend');
  legend.replaceChildren();
  for (const [status] of states) {
    const n = graph.Nodes.filter(t=>t.Status === status).length;
    if (n) {
      const key = statusLabel(status);
      key.append(' ' + n);
      legend.append(key);
    }
  }
  if (edges.some(e => e.conditional)) legend.append(el('span','conditional-key','Conditional edge'));
}
function showChild(n,g) {
  path.push({graph,node:n});
  openGraph(g);
}
function detail(n) {
  const box = byId('detail');
  const head = el('div','line');
  head.append(el('h3','',n.id),statusLabel(n.Status,'badge'));
  const facts = el('div','facts');
  for (const [label,value] of [['Duration',time(n.Duration)],['Attempts',attempts(n).length],['Retries',n.Retries]]) {
    const metric = el('div','metric');
    metric.append(el('span','',label),el('b','',value));
    facts.append(metric);
  }
  box.replaceChildren(head,el('p','sub',n.component),facts);
  const section = (name,num) => box.append(el('p','label',name + ' · ' + num));
  function jump(text,target,click) {
    const b = paint(action('link',undefined,click),target.Status);
    b.title = text;
    b.append(el('i','dot'),el('span','ellipsis',text),el('span','tail',time(target.Duration)),el('span','arrow','›'));
    box.append(b);
  }
  if (children(n).length) {
    section(n.component === 'Loop' && children(n)[0].Iteration ? 'Iterations' : 'Child workflows',children(n).length);
    children(n).forEach(g=>jump(childTitle(g),g,()=>showChild(n,g)));
  }
  if (attempts(n).length) {
    section('Execution attempts',attempts(n).length);
    for (const a of attempts(n)) {
      const row = el('div','attempt');
      row.append(el('span','', 'Attempt ' + a.Number),statusLabel(a.Status),el('span','tail',time(a.Duration)));
      box.append(row);
      if (a.RetryDelay) box.append(el('p','delay','Retry scheduled after ' + time(a.RetryDelay)));
    }
  }
  function related(label,tasks) {
    if (!tasks.length) return;
    section(label,tasks.length);
    tasks.forEach(other=>jump(other.id,other,()=>select(other,true)));
  }
  related('Depends on',parents(n).map(d=>graph.Nodes.find(other=>other.id===d.id)));
  related('Downstream',graph.Nodes.filter(other=>parents(other).some(d=>d.id===n.id)));
  box.scrollTop = 0;
}
function select(n,focus = false) {
  selected = n;
  inspector.hidden = !n;
  for (const [task,button] of nodeButtons) {
    for (const b of [button,rows.get(task)]) {
      b.classList.toggle('selected',task === n);
      b.setAttribute('aria-pressed',String(task === n));
    }
  }
  for (const link of links) {
    const hot = link.from === n || link.to === n;
    link.edge.classList.toggle('hot',hot);
    link.tip.setAttribute('fill',hot ? '#5146d8' : '#a0acc2');
  }
  if (!n) return;
  detail(n);
  if (!focus) return;
  if (canvas.hidden) {
    rows.get(n).scrollIntoView({block:'nearest'});
  } else {
    const p = positions.get(n.id);
    zoom = Math.max(.8,zoom);
    x = canvas.clientWidth/2 - (p.x+cardW/2)*zoom;
    y = (canvas.clientHeight-(small.matches ? inspector.offsetHeight : 0))/2 - (p.y+cardH/2)*zoom;
    transform();
  }
}
function card(n,p) {
  const b = paint(action('node',undefined,()=>select(n)),n.Status);
  b.title = n.id + ' · ' + n.component;
  Object.assign(b.style,{width:cardW+'px',height:cardH+'px',left:p.x+'px',top:p.y+'px'});
  const top = el('span','node-top');
  const icon = (states.get(n.Status) || states.get('pending'))[1];
  top.append(el('span','mark',icon),el('strong','ellipsis',n.id));
  if (children(n).length) top.append(el('span','nested','↳ ' + children(n).length));
  const bottom = el('span','node-bottom');
  bottom.append(statusLabel(n.Status),el('span','',time(n.Duration)));
  b.append(top,el('span','node-name ellipsis',n.component),bottom);
  nodeButtons.set(n,b);
  return b;
}
function taskRow(n,longest) {
  const row = paint(action('list-row',undefined,()=>select(n)),n.Status);
  const bar = el('span','bar'), fill = el('i');
  fill.style.width = (longest ? Math.max(0,100*n.Duration/longest) : 0) + '%';
  bar.append(fill);
  row.append(el('strong','ellipsis',n.id),el('span','component ellipsis',n.component),statusLabel(n.Status),bar,el('span','tail',time(n.Duration)));
  row.title = n.id;
  rows.set(n,row);
  return row;
}
function svg(tag,attrs) {
  const element = document.createElementNS('http://www.w3.org/2000/svg',tag);
  for (const [k,v] of Object.entries(attrs)) element.setAttribute(k,v);
  byId('edges').append(element);
  return element;
}
// Route long edges around intermediate layers. Swap axes on narrow screens.
function edge(from,to,conditional) {
  const a=positions.get(from.id), b=positions.get(to.id);
  const u = vertical ? a.y+cardH : a.x+cardW, v = vertical ? a.x+cardW/2 : a.y+cardH/2;
  const end = vertical ? b.y : b.x, dest = vertical ? b.x+cardW/2 : b.y+cardH/2;
  const point = (i,j) => vertical ? j+','+i : i+','+j;
  const mid=(u+end)/2;
  let d = 'M'+point(u,v);
  if (to.Column-from.Column > 1) {
    d += ' H' + (u+24) + ' V16 H' + (end-24) + ' V' + dest + ' H' + (end-6);
    if (vertical) d = 'M'+point(u,v)+' V'+(u+24)+' H7 V'+(end-24)+' H'+dest+' V'+(end-6);
  } else {
    d+=' C'+point(mid,v)+' '+point(mid,dest)+' '+point(end-6,dest);
  }
  const line=svg('path',{d,class:'edge'+(conditional?' conditional':'')});
  const tip=svg('polygon',{points:[point(end,dest),point(end-8,dest-4),point(end-8,dest+4)].join(' '),fill:'#a0acc2'});
  links.push({edge:line,tip,from,to});
}
function draw() {
  vertical=small.matches;
  const compact=vertical && graph.Rows>1;
  between=compact ? 12 : 46;
  margin=compact ? 14 : 32;
  const room=byId('canvas').parentElement.clientWidth-24-2*margin-between*(graph.Rows-1);
  cardW=compact ? Math.min(192,Math.max(108,Math.floor(room/graph.Rows))) : 214;
  plane.classList.toggle('compact',compact);
  positions.clear(); nodeButtons.clear(); rows.clear(); links.length=0;
  byId('nodes').replaceChildren(); byId('edges').replaceChildren(); byId('list').replaceChildren();
  width = vertical ? graph.Rows*(cardW+between)-between+margin*2 : graph.Columns*(cardW+gap)-gap;
  height = vertical ? graph.Columns*(cardH+gap)-gap : graph.Rows*(cardH+between)-between+64;
  Object.assign(plane.style,{width:width+'px',height:height+'px'});
  byId('edges').setAttribute('width',width);
  byId('edges').setAttribute('height',height);
  const lookup=new Map(graph.Nodes.map(n=>[n.id,n]));
  const longest=graph.Nodes.reduce((m,n)=>Math.max(m,n.Duration),0);
  for (const n of graph.Nodes) {
    const p = vertical ? {x:margin+n.Row*(cardW+between),y:n.Column*(cardH+gap)} :
      {x:n.Column*(cardW+gap),y:32+n.Row*(cardH+between)};
    positions.set(n.id,p);
    byId('nodes').append(card(n,p));
    byId('list').append(taskRow(n,longest));
  }
  for (const n of graph.Nodes) {
    for (const d of parents(n)) edge(lookup.get(d.id),n,!!d.conditional);
  }
}
function transform() {
  plane.style.transform='translate('+x+'px,'+y+'px) scale('+zoom+')';
  byId('percent').textContent=Math.round(zoom*100)+'%';
}
function fit() {
  if (canvas.hidden) return;
  const w=canvas.clientWidth, h=canvas.clientHeight-52;
  zoom=Math.max(.12,Math.min(1.08,(w-(vertical ? 24 : 40))/width,(h-28)/height));
  x=(w-width*zoom)/2;
  y=(h-height*zoom)/2+6;
  transform();
}
function scale(to,cx=canvas.clientWidth/2,cy=canvas.clientHeight/2) {
  const z=Math.min(2.2,Math.max(.12,to));
  x=cx+(x-cx)*z/zoom; y=cy+(y-cy)*z/zoom;
  zoom=z;
  transform();
}
function openGraph(g,n) {
  graph=g;
  summary();
  draw();
  const important = graph.Nodes.find(t=>['failure','blocked','running'].includes(t.Status)) ||
    graph.Nodes.find(t=>children(t).length) || graph.Nodes[0];
  select(small.matches ? null : n || important);
  fit();
}
function mode(list) {
  canvas.hidden=list; byId('list').hidden=!list;
  byId('graphButton').setAttribute('aria-pressed',String(!list));
  byId('listButton').setAttribute('aria-pressed',String(list));
  if (small.matches) select(null);
  fit();
}
byId('graphButton').onclick=()=>mode(false);
byId('listButton').onclick=()=>mode(true);
byId('mode').textContent=root.Sessions ? 'Execution report' : 'Workflow plan';
byId('close').onclick=()=>select(null);
byId('fit').onclick=fit;
byId('plus').onclick=()=>scale(zoom*1.22);
byId('minus').onclick=()=>scale(zoom/1.22);
byId('percent').onclick=()=>scale(1);
canvas.addEventListener('wheel',e=>{
  e.preventDefault();
  const r=canvas.getBoundingClientRect();
  scale(zoom*Math.exp(-e.deltaY*.0018),e.clientX-r.left,e.clientY-r.top);
},{passive:false});
canvas.onpointerdown=e=>{
  if (e.target.closest('button') || e.button!==0) return;
  canvas.setPointerCapture(e.pointerId);
  canvas.classList.add('drag');
  dragging={id:e.pointerId,x:e.clientX-x,y:e.clientY-y};
};
canvas.onpointermove=e=>{
  if (!dragging || dragging.id!==e.pointerId) return;
  x=e.clientX-dragging.x; y=e.clientY-dragging.y;
  transform();
};
canvas.onlostpointercapture=()=>{dragging=null;canvas.classList.remove('drag');};
document.onkeydown=e=>{
  if (e.key==='Escape') select(null);
};
small.addEventListener('change',()=>openGraph(graph,selected));
new ResizeObserver(fit).observe(canvas);
openGraph(root);
