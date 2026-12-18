// JS kecil tanpa dependensi.
function checkAll(box){box.closest('table').querySelectorAll('tbody input[type=checkbox]').forEach(c=>c.checked=box.checked)}
function filterTable(inp){const q=inp.value.toLowerCase();const t=inp.closest('form,.card').querySelector('table');
  t.querySelectorAll('tbody tr').forEach(r=>{r.style.display=r.textContent.toLowerCase().includes(q)?'':'none'})}
function confirmAct(f){const a=f.act.value;if(!a){alert('Pilih aksi dulu.');return false}
  if(a.startsWith('remove'))return confirm('Yakin menghapus? Tindakan ini tidak bisa dibatalkan.');return true}
function askConfirm(f,op,session){const v=prompt('Ketik nama session "'+session+'" untuk '+op+' router:');if(v!==session)return false;f.confirm.value=v;return true}
function fmtBps(b){const u=['bps','Kbps','Mbps','Gbps'];let i=0;while(b>=1000&&i<u.length-1){b/=1000;i++}return b.toFixed(i?1:0)+' '+u[i]}

// grafik traffic sederhana di <canvas>
function trafficChart(url,getIface){
  const cv=document.getElementById('chart');if(!cv)return;const ctx=cv.getContext('2d');const rx=[],tx=[],N=40;
  function draw(){const W=cv.width=cv.clientWidth*devicePixelRatio,H=cv.height=cv.clientHeight*devicePixelRatio;ctx.clearRect(0,0,W,H);
    const max=Math.max(1,...rx,...tx);[[rx,'#2fb37d'],[tx,'#e0645d']].forEach(([d,c])=>{ctx.strokeStyle=c;ctx.lineWidth=2*devicePixelRatio;ctx.beginPath();
    d.forEach((v,i)=>{const x=i*W/(N-1),y=H-(v/max)*(H-10*devicePixelRatio)-4;i?ctx.lineTo(x,y):ctx.moveTo(x,y)});ctx.stroke()});
    ctx.fillStyle='#9aa3b2';ctx.font=(11*devicePixelRatio)+'px sans-serif';ctx.fillText(fmtBps(max),6,14*devicePixelRatio)}
  async function tick(){try{const i=getIface?getIface():'';const r=await fetch(url+(i?'?iface='+encodeURIComponent(i):''));if(r.ok){const j=await r.json();
    rx.push(j.rx);tx.push(j.tx);if(rx.length>N){rx.shift();tx.shift()}document.getElementById('t-rx').textContent=fmtBps(j.rx);
    document.getElementById('t-tx').textContent=fmtBps(j.tx);draw()}}catch(e){}setTimeout(tick,2000)}
  tick();return ()=>{rx.length=0;tx.length=0}}

document.addEventListener('DOMContentLoaded',()=>{
  // dashboard auto-reload
  const d=document.getElementById('dash');
  if(d){trafficChart(d.dataset.traffic);const sec=Math.max(5,+d.dataset.reload||10);
    const set=(id,v)=>{const e=document.getElementById(id);if(e)e.textContent=v};
    setInterval(async()=>{try{const r=await fetch(d.dataset.url);if(!r.ok)return;const j=await r.json(),s=j.stats;
      set('d-date',s.Date+' '+s.Time);set('d-uptime',s.Uptime);set('d-cpu',s.CPU);set('d-mem',s.FreeMem);set('d-hsa',s.HSActive);
      set('d-hsu',s.HSUsers);set('d-ppa',s.PPPActive);set('d-it',j.income_today);set('d-im',j.income_month)}catch(e){}},sec*1000)}
  const tp=document.getElementById('trafficpage');
  if(tp){const sel=document.getElementById('ifsel');const reset=trafficChart(tp.dataset.traffic,()=>sel.value);sel.onchange=reset}
  // router form: port default & tes koneksi
  const rf=document.getElementById('rform');
  if(rf){const ct=document.getElementById('ctype'),port=document.getElementById('port');
    ct.onchange=()=>{port.value={'api':8728,'api-ssl':8729,'rest':443}[ct.value]};
    document.getElementById('btntest').onclick=async()=>{const out=document.getElementById('testres');out.textContent='Menghubungkan…';
      const r=await fetch('/routers/test',{method:'POST',body:new FormData(rf)});out.textContent=await r.text()}}
});
document.addEventListener('DOMContentLoaded',()=>{
  const tf=document.getElementById('tplform');
  if(tf){document.getElementById('btnprev').onclick=async()=>{
    const r=await fetch('/templates/preview',{method:'POST',body:new FormData(tf)});const html=await r.text();
    const wdw=window.open('','preview');if(!r.ok){wdw.document.body.innerText='Galat: '+html;return}
    wdw.document.open();wdw.document.write(html);wdw.document.close()}}
});
// grafik batang sederhana tanpa library
function shortMoney(v){if(v>=1e6)return (v/1e6).toFixed(v>=1e7?0:1)+'jt';if(v>=1e3)return (v/1e3).toFixed(0)+'rb';return String(Math.round(v))}
function barChart(cv,labels,values,cur){
  const dpr=devicePixelRatio||1,W=cv.width=cv.clientWidth*dpr,H=cv.height=cv.clientHeight*dpr,ctx=cv.getContext('2d');
  const padL=44*dpr,padB=22*dpr,padT=10*dpr,max=Math.max(1,...values),n=values.length||1,bw=(W-padL)/n;
  ctx.font=(10*dpr)+'px sans-serif';ctx.fillStyle='#9aa3b2';ctx.strokeStyle='#434b59';
  for(let g=0;g<=4;g++){const y=padT+(H-padT-padB)*g/4;ctx.beginPath();ctx.moveTo(padL,y);ctx.lineTo(W,y);ctx.stroke();ctx.fillText(shortMoney(max*(1-g/4)),2,y+3*dpr)}
  const step=Math.ceil(n/16);
  values.forEach((v,i)=>{const h=(H-padT-padB)*v/max,x=padL+i*bw+bw*.15;ctx.fillStyle=v?'#3c9ee5':'#3a414d';ctx.fillRect(x,H-padB-h,bw*.7,Math.max(h,v?2:1));
    if(i%step===0){ctx.fillStyle='#9aa3b2';let l=String(labels[i]);if(l.length>8)l=l.slice(0,8);ctx.fillText(l,x,H-6*dpr)}});
  cv.title=labels.map((l,i)=>l+': '+(cur||'')+' '+Math.round(values[i]).toLocaleString('id-ID')).join('\n')}
document.addEventListener('DOMContentLoaded',()=>{
  const ch=document.getElementById('charts');if(!ch)return;const data=JSON.parse(ch.dataset.charts);
  const draw=()=>document.querySelectorAll('canvas.bar').forEach(cv=>{const d=data[cv.dataset.key];if(d)barChart(cv,d.labels||[],d.values||[],data.currency)});
  draw();addEventListener('resize',draw)});
