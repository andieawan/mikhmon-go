// Go-Router — JS kecil tanpa dependensi.
const $=(s,r=document)=>r.querySelector(s),$$=(s,r=document)=>[...r.querySelectorAll(s)];
const cssVar=n=>getComputedStyle(document.documentElement).getPropertyValue(n).trim();

/* ---------- util tabel & form ---------- */
function checkAll(box){const t=box.closest('table');$$('tbody input[type=checkbox]',t).forEach(c=>{c.checked=box.checked});updateSel(t.closest('form'))}
function updateSel(f){if(!f)return;const n=$$('tbody input[type=checkbox]:checked',f).length;
  $$('tbody tr',f).forEach(tr=>{const c=$('input[type=checkbox]',tr);tr.classList.toggle('sel',!!(c&&c.checked))});
  const b=$('.selcount',f);if(b){b.textContent=n+' dipilih';b.classList.toggle('on',n>0)}
  $$('[data-needsel]',f).forEach(x=>{x.disabled=n===0;x.title=n?'':'Centang item dulu'})}
function filterTable(inp){const q=inp.value.toLowerCase();const t=$('table',inp.closest('form,.card'));
  $$('tbody tr',t).forEach(r=>{r.style.display=r.textContent.toLowerCase().includes(q)?'':'none'})}
function confirmAct(f){const a=f.act.value;if(!a){toast('Pilih aksi dulu.','warn');return false}
  const n=$$('tbody input[type=checkbox]:checked',f).length;
  if(!a.includes('expired')&&a!=='remove-comment'&&n===0){toast('Centang minimal satu baris.','warn');return false}
  if(a.startsWith('remove'))return confirm('Yakin menghapus? Tindakan ini tidak bisa dibatalkan.');return true}
function askConfirm(f,op,session){const v=prompt('Ketik nama session "'+session+'" untuk '+op+' router:');if(v!==session)return false;f.confirm.value=v;return true}
function fmtBps(b){const u=['bps','Kbps','Mbps','Gbps'];let i=0;while(b>=1000&&i<u.length-1){b/=1000;i++}return b.toFixed(i?1:0)+' '+u[i]}

/* ---------- toast ---------- */
function toast(msg,kind){const box=$('#toasts');if(!box)return alert(msg);const t=document.createElement('div');t.className='toast'+(kind?' '+kind:'');
  t.textContent=msg;decorateToast(t);box.appendChild(t)}
function decorateToast(t){const m=t.textContent;if(/^(Gagal|❌|Galat)|gagal|tidak valid|salah/i.test(m))t.classList.add('err');else if(/^⚠️|belum/i.test(m)&&!t.classList.contains('err'))t.classList.add('warn');
  const x=document.createElement('button');x.type='button';x.setAttribute('aria-label','Tutup');x.textContent='×';x.onclick=()=>t.remove();t.appendChild(x);
  if(!t.classList.contains('err'))setTimeout(()=>{t.style.transition='opacity .3s';t.style.opacity=0;setTimeout(()=>t.remove(),300)},6000)}

/* ---------- grafik ---------- */
function trafficChart(url,getIface){
  const cv=$('#chart');if(!cv)return;const ctx=cv.getContext('2d');const rx=[],tx=[],N=40;
  function draw(){const d=devicePixelRatio||1,W=cv.width=cv.clientWidth*d,H=cv.height=cv.clientHeight*d;ctx.clearRect(0,0,W,H);
    const max=Math.max(1,...rx,...tx);
    [[rx,'#18b67a'],[tx,'#4f7cff']].forEach(([s,c])=>{if(!s.length)return;const pts=s.map((v,i)=>[i*W/(N-1),H-(v/max)*(H-14*d)-4]);
      ctx.beginPath();pts.forEach(([x,y],i)=>i?ctx.lineTo(x,y):ctx.moveTo(x,y));ctx.strokeStyle=c;ctx.lineWidth=2*d;ctx.stroke();
      ctx.lineTo(pts[pts.length-1][0],H);ctx.lineTo(pts[0][0],H);ctx.closePath();const g=ctx.createLinearGradient(0,0,0,H);g.addColorStop(0,c+'55');g.addColorStop(1,c+'00');ctx.fillStyle=g;ctx.fill()});
    ctx.fillStyle=cssVar('--mut');ctx.font=(11*d)+'px sans-serif';ctx.fillText(fmtBps(max),8*d,14*d)}
  async function tick(){if(document.hidden){setTimeout(tick,2000);return}
    try{const i=getIface?getIface():'';const r=await fetch(url+(i?'?iface='+encodeURIComponent(i):''));if(r.ok){const j=await r.json();
    rx.push(j.rx);tx.push(j.tx);if(rx.length>N){rx.shift();tx.shift()}$('#t-rx').textContent=fmtBps(j.rx);$('#t-tx').textContent=fmtBps(j.tx);draw()}}catch(e){}
    setTimeout(tick,2000)}
  tick();return()=>{rx.length=0;tx.length=0}}
function shortMoney(v){if(v>=1e6)return(v/1e6).toFixed(v>=1e7?0:1)+'jt';if(v>=1e3)return(v/1e3).toFixed(0)+'rb';return String(Math.round(v))}
function barChart(cv,labels,values,cur){
  const d=devicePixelRatio||1,W=cv.width=cv.clientWidth*d,H=cv.height=cv.clientHeight*d,ctx=cv.getContext('2d');
  const padL=46*d,padB=24*d,padT=12*d,max=Math.max(1,...values),n=values.length||1,bw=(W-padL)/n;
  ctx.font=(10.5*d)+'px sans-serif';ctx.fillStyle=cssVar('--mut');ctx.strokeStyle=cssVar('--line');ctx.lineWidth=d;
  for(let g=0;g<=4;g++){const y=padT+(H-padT-padB)*g/4;ctx.beginPath();ctx.moveTo(padL,y);ctx.lineTo(W,y);ctx.stroke();ctx.fillText(shortMoney(max*(1-g/4)),4*d,y+4*d)}
  const step=Math.ceil(n/14),grad=ctx.createLinearGradient(0,padT,0,H-padB);grad.addColorStop(0,'#7c5cff');grad.addColorStop(1,'#4f7cff');
  values.forEach((v,i)=>{const h=(H-padT-padB)*v/max,w=Math.min(bw*.64,56*d),x=padL+i*bw+(bw-w)/2,y=H-padB-h;ctx.fillStyle=v?grad:cssVar('--line');
    const rr=Math.min(4*d,w/2,h);ctx.beginPath();if(ctx.roundRect)ctx.roundRect(x,y,w,Math.max(h,v?2:1),[rr,rr,0,0]);else ctx.rect(x,y,w,Math.max(h,1));ctx.fill();
    if(i%step===0){ctx.fillStyle=cssVar('--mut');let l=String(labels[i]);if(l.length>9)l=l.slice(0,9);ctx.fillText(l,x,H-7*d)}});
  cv.title=labels.map((l,i)=>l+': '+(cur||'')+' '+Math.round(values[i]).toLocaleString('id-ID')).join('\n')}
function drawCharts(){const ch=$('#charts');if(!ch)return;const data=JSON.parse(ch.dataset.charts);
  $$('canvas.bar').forEach(cv=>{const d=data[cv.dataset.key];if(d)barChart(cv,d.labels||[],d.values||[],data.currency)})}

/* ---------- command palette ---------- */
function openPalette(){const dlg=$('#palette');if(!dlg)return;const items=$$('#sidenav a').map(a=>{let g=a.previousElementSibling;while(g&&!g.classList.contains('grp'))g=g.previousElementSibling;const sub=a.closest('details');if(!g&&sub){g=sub.previousElementSibling;while(g&&!g.classList.contains('grp'))g=g.previousElementSibling}return{t:a.textContent.trim(),h:a.getAttribute('href'),html:a.innerHTML,g:g?g.textContent:''}});
  const q=$('#pq'),ul=$('#pl');let sel=0,list=items;
  function render(){const s=q.value.toLowerCase();list=items.filter(i=>i.t.toLowerCase().includes(s));sel=Math.min(sel,Math.max(0,list.length-1));
    ul.innerHTML='';list.forEach((it,i)=>{const li=document.createElement('li');if(i===sel)li.className='on';const a=document.createElement('a');a.href=it.h;a.innerHTML=it.html;const sm=document.createElement('small');sm.textContent=it.g;a.appendChild(sm);li.appendChild(a);ul.appendChild(li)})}
  q.value='';render();dlg.showModal();q.focus();
  q.oninput=()=>{sel=0;render()};q.onkeydown=e=>{if(e.key==='ArrowDown'){sel=Math.min(sel+1,list.length-1);render();e.preventDefault()}
    else if(e.key==='ArrowUp'){sel=Math.max(sel-1,0);render();e.preventDefault()}else if(e.key==='Enter'&&list[sel]){location=list[sel].h}};
  dlg.onclick=e=>{if(e.target===dlg)dlg.close()}}

document.addEventListener('DOMContentLoaded',()=>{
  // hitung mundur idle timeout (seperti Mikhmon); habis -> muat ulang, server mengeluarkan sesi
  const idleMin=+document.body.dataset.idle||0,pill=$('#idlepill');
  if(idleMin&&pill){let left=idleMin*60;pill.hidden=false;const b=$('b',pill);
    const show=()=>{b.textContent=Math.floor(left/60)+':'+String(left%60).padStart(2,'0');pill.classList.toggle('warn',left<=60)};show();
    setInterval(()=>{left--;if(left<=0){location.reload();return}show()},1000)}
  // tema
  $$('[data-theme-toggle]').forEach(b=>b.onclick=()=>{const h=document.documentElement,t=h.dataset.theme==='dark'?'light':'dark';h.dataset.theme=t;
    try{localStorage.setItem('mg-theme',t)}catch(e){}drawCharts()});
  // navigasi mobile
  $$('[data-nav]').forEach(b=>b.addEventListener('click',()=>document.body.classList.toggle('navopen')));
  // palette
  $$('[data-palette]').forEach(b=>b.onclick=openPalette);
  addEventListener('keydown',e=>{if((e.ctrlKey||e.metaKey)&&e.key.toLowerCase()==='k'){e.preventDefault();openPalette()}
    if(e.key==='Escape'){document.body.classList.remove('navopen');$$('details.usermenu[open]').forEach(d=>d.open=false)}});
  document.addEventListener('click',e=>{$$('details.usermenu[open]').forEach(d=>{if(!d.contains(e.target))d.open=false})});
  // toast dari server
  $$('#toasts .toast').forEach(decorateToast);
  // tombol loading saat submit (kecuali form target _blank)
  document.addEventListener('submit',e=>{const f=e.target;if(e.defaultPrevented||f.target==='_blank'||f.method==='get')return;
    const b=e.submitter||$('button:not([type=button])',f);if(b&&b.classList.contains('btn')){setTimeout(()=>{b.classList.add('loading');b.disabled=true},0)}});
  // indikator pindah halaman: server bisa butuh beberapa detik menunggu router
  const nb=document.createElement('div');nb.id='navbar';document.body.appendChild(nb);
  const navStart=()=>{nb.classList.remove('on');void nb.offsetWidth;nb.classList.add('on')};
  document.addEventListener('click',e=>{const a=e.target.closest&&e.target.closest('a[href]');if(!a||e.defaultPrevented||e.button||e.ctrlKey||e.metaKey||e.shiftKey||e.altKey)return;
    if(a.target||a.hasAttribute('download')||a.origin!==location.origin||a.getAttribute('href').startsWith('#')||a.href.startsWith('javascript:'))return;navStart()});
  document.addEventListener('submit',e=>{const f=e.target;if(!e.defaultPrevented&&f.target!=='_blank')setTimeout(()=>{if(!e.defaultPrevented)navStart()},0)});
  addEventListener('pageshow',()=>nb.classList.remove('on'));
  addEventListener('pageshow',()=>$$('.btn.loading').forEach(b=>{b.classList.remove('loading');b.disabled=false}));
  // tabel: label untuk tampilan kartu di HP + hitung baris terpilih
  $$('table.tbl').forEach(t=>{const hs=$$('thead th',t).map(th=>th.textContent.trim());if(!hs.length)return;t.classList.add('cards');
    $$('tbody tr',t).forEach(tr=>$$('td',tr).forEach((td,i)=>{if(!td.hasAttribute('data-label'))td.setAttribute('data-label',td.colSpan>1?'':(hs[i]||''))}))});
  $$('form').forEach(f=>{if($('tbody input[type=checkbox]',f)){f.addEventListener('change',()=>updateSel(f));updateSel(f)}});
  // dashboard auto-reload
  const d=$('#dash');
  if(d){trafficChart(d.dataset.traffic);const sec=Math.max(5,+d.dataset.reload||10);const set=(id,v)=>{const e=document.getElementById(id);if(e)e.textContent=v};
    setInterval(async()=>{if(document.hidden)return;try{const r=await fetch(d.dataset.url);if(!r.ok)return;const j=await r.json(),s=j.stats;
      set('d-date',s.Date+' '+s.Time);set('d-uptime',s.Uptime);set('d-cpu',s.CPU);set('d-mem',s.FreeMem);set('d-hsa',s.HSActive);
      set('d-hsu',s.HSUsers);set('d-ppa',s.PPPActive);set('d-it',j.income_today);set('d-im',j.income_month);set('d-tt',j.total_today);set('d-tt2',j.total_today);set('d-tm',j.total_month)}catch(e){}},sec*1000)}
  const tp=$('#trafficpage');if(tp){const sel=$('#ifsel');const reset=trafficChart(tp.dataset.traffic,()=>sel.value);sel.onchange=reset}
  // form router
  const rf=$('#rform');
  // menu samping: grup terlipat, cukup satu terbuka (akordeon); pilihan diingat per perangkat
  const grps=$$('#sidenav details.navgrp');if(grps.length){let saved=null;try{saved=localStorage.getItem('mg-navgrp')}catch(e){}
    if(!grps.some(g=>g.hasAttribute('data-cur'))){const want=saved||grps[0].dataset.g;grps.forEach(g=>g.open=g.dataset.g===want)}
    grps.forEach(g=>g.addEventListener('toggle',()=>{if(!g.open)return;grps.forEach(o=>{if(o!==g)o.open=false});try{localStorage.setItem('mg-navgrp',g.dataset.g)}catch(e){}}))}
  if(location.hash.length>1){const a=document.getElementById(location.hash.slice(1));if(a&&a.tagName==='DETAILS')a.open=true}
  document.addEventListener('click',e=>{const b=e.target.closest('[data-open]');if(!b)return;const d=document.getElementById(b.dataset.open);if(d){d.open=true;d.scrollIntoView({block:'start',behavior:'smooth'})}});
  const pm=$('#paymonths'),pa=$('#payamount'),pt=$('#paytotal');if(pm&&pa&&pt){const u=()=>{const n=+pm.value,v=+pa.value||0;pt.textContent=n>1?('Total dibayar: '+(n*v).toLocaleString('id-ID')+' untuk '+n+' bulan'):''};pm.onchange=u;pa.oninput=u;u()}
  // salin ke clipboard
  $$('[data-copy]').forEach(b=>b.onclick=async()=>{const t=$(b.dataset.copy).textContent;try{await navigator.clipboard.writeText(t)}catch(e){const r=document.createRange();r.selectNodeContents($(b.dataset.copy));const sel=getSelection();sel.removeAllRanges();sel.addRange(r);document.execCommand('copy')}toast('Script disalin.')});
  // status WireGuard
  const wgt=$('#wgtbl')||$('#wgone');if(wgt){const tick=async()=>{try{const d=await(await fetch(wgt.dataset.status)).json();
    const rows=wgt.id==='wgone'?[wgt]:$$('tbody tr[data-id]',wgt);rows.forEach(el=>{const x=d[el.dataset.id];if(!x)return;
      $('.st',el).innerHTML=x.connected?'<span class="badge b-lunas">terhubung</span>':'<span class="badge b-nonaktif">menunggu router…</span>';$('.ago',el).textContent=x.ago;$('.ep',el).textContent=x.endpoint||''})}catch(e){}};setInterval(tick,5000)}
  if(rf&&$('#via')){const via=$('#via'),vu=()=>{const wg=via.value==='wg';$('#row-host').hidden=wg;$('#row-wg').hidden=!wg;$('#hosthint').hidden=wg;$('#host').required=!wg};via.onchange=vu;vu()}
  if(rf){const ct=$('#ctype'),port=$('#port');const tls=$('#tlsopt'),lab=$('#ctlabel'),upd=()=>{tls.style.display=ct.value==='api'?'none':'';lab.textContent=ct.value};ct.onchange=upd;upd();
    const run=(btn,url,wait)=>async()=>{const b=$(btn),out=$('#testres');b.classList.add('loading');b.disabled=true;out.className='testres';out.textContent=wait;
      try{const r=await fetch(url,{method:'POST',body:new FormData(rf)});const t=await r.text();out.textContent=t;out.classList.add(t.startsWith('✅')?'ok':'bad')}
      catch(err){out.textContent='Gagal: '+err;out.classList.add('bad')}b.classList.remove('loading');b.disabled=false};
    $('#btntest').onclick=run('#btntest','/routers/test','Menghubungkan ke router…');$('#btnping').onclick=run('#btnping','/routers/ping','Ping…')}
  // preview template voucher
  const tf=$('#tplform');
  if(tf){$('#btnprev').onclick=async()=>{const r=await fetch('/templates/preview',{method:'POST',body:new FormData(tf)});const html=await r.text();
    if(!r.ok){toast('Template galat: '+html,'err');return}const w=window.open('','preview');w.document.open();w.document.write(html);w.document.close()}}
  // halaman WhatsApp: perbarui QR & status otomatis
  const wb=$('#wabox');
  if(wb&&(wb.dataset.state==='qr'||wb.dataset.state==='connecting')){
    setInterval(async()=>{try{const r=await fetch('/wa/status');const j=await r.json();
      if(j.state!==wb.dataset.state){location.reload();return}
      const img=$('#waqr');if(img&&j.qr)img.src='/wa/qr.png?t='+Date.now()}catch(e){}},3000)}
  drawCharts();let rt;addEventListener('resize',()=>{clearTimeout(rt);rt=setTimeout(drawCharts,150)});
});

// tombol kembali ke atas
(function(){const b=document.getElementById('totop');if(!b)return;
  const f=()=>b.classList.toggle('show',scrollY>400);addEventListener('scroll',f,{passive:true});f();
  b.addEventListener('click',()=>scrollTo({top:0,behavior:matchMedia('(prefers-reduced-motion: reduce)').matches?'auto':'smooth'}));})();

// broadcast WA: templat cepat, cek penerima, status berjalan
(function(){const f=document.getElementById('bcform');if(!f)return;const ta=f.querySelector('textarea');
  f.querySelectorAll('[data-tpl]').forEach(b=>b.addEventListener('click',()=>{ta.value=b.dataset.tpl;ta.focus()}));
  const out=document.getElementById('bcout');
  document.getElementById('bcprev').addEventListener('click',async()=>{const fd=new FormData(f);fd.set('preview','1');if(!fd.get('text'))fd.set('text','{nama}');
    try{const j=await(await fetch(f.action,{method:'POST',body:fd})).json();out.textContent='';const b=document.createElement('b');b.textContent=j.count+' penerima';out.append(b,': '+j.names.slice(0,40).join(', ')+(j.names.length>40?' …':''));
      if(j.sample){const p=document.createElement('div');p.className='muted';p.style.whiteSpace='pre-wrap';p.textContent='Contoh: '+j.sample;out.append(p)}}catch(e){out.textContent='Gagal memeriksa penerima.'}});
  const st=document.getElementById('bcstat');if(st&&st.dataset.run){const t=setInterval(async()=>{try{const j=await(await fetch(st.dataset.url)).json();
    st.textContent='Broadcast '+j.Started+': '+j.Sent+' terkirim, '+j.Failed+' gagal dari '+j.Total+(j.Running?' — sedang berjalan…':' — selesai '+j.Done);if(!j.Running)clearInterval(t)}catch(e){}},4000)}})();

// tes koneksi PPPoE: trafik langsung (rx router = upload pelanggan, tx router = download pelanggan)
(function(){const box=document.getElementById('livetest');if(!box)return;
  const dn=document.getElementById('lt-down'),up=document.getElementById('lt-up'),dm=document.getElementById('lt-dmax'),um=document.getElementById('lt-umax'),again=document.getElementById('lt-again');
  let t,n,maxD=0,maxU=0;
  function run(){n=0;again.hidden=true;clearInterval(t);t=setInterval(async()=>{if(++n>120){clearInterval(t);again.hidden=false;return}
    try{const j=await(await fetch(box.dataset.url,{cache:'no-store'})).json();if(j.error)return;
      maxD=Math.max(maxD,j.tx);maxU=Math.max(maxU,j.rx);dn.textContent=fmtBps(j.tx);up.textContent=fmtBps(j.rx);dm.textContent=fmtBps(maxD);um.textContent=fmtBps(maxU)}catch(e){}},1000)}
  again.addEventListener('click',run);run()})();

// PWA: daftarkan service worker & tombol "Pasang aplikasi"
(function(){
  if ('serviceWorker' in navigator && (location.protocol === 'https:' || location.hostname === 'localhost')) {
    addEventListener('load', function(){ navigator.serviceWorker.register('/sw.js').catch(function(){}); });
  }
  var btn = document.getElementById('pwa-install'), ev = null;
  if (!btn) return;
  addEventListener('beforeinstallprompt', function(e){ e.preventDefault(); ev = e; btn.hidden = false; });
  btn.addEventListener('click', function(){
    if (!ev) return;
    ev.prompt();
    ev.userChoice.finally(function(){ ev = null; btn.hidden = true; });
  });
  addEventListener('appinstalled', function(){ btn.hidden = true; });
})();
// warna bilah status HP mengikuti tema
(function(){
  var m = document.querySelector('meta[name=theme-color]'); if (!m) return;
  var set = function(){ m.content = document.documentElement.dataset.theme === 'light' ? '#f4f6fa' : '#0e1116'; };
  set(); new MutationObserver(set).observe(document.documentElement, {attributes: true, attributeFilter: ['data-theme']});
})();
