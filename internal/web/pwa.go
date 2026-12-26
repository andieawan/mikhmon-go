package web

import (
	"net/http"
	"strings"
)

// PWA: manifest + service worker supaya panel bisa dipasang di layar utama HP
// (tampil layar penuh seperti aplikasi). Service worker hanya meng-cache file
// statis & halaman offline — halaman berisi data router selalu diambil dari server.

const pwaManifest = `{
  "name": "Go-Router",
  "short_name": "Go-Router",
  "description": "Panel MikroTik hotspot, PPPoE & tagihan",
  "id": "/",
  "start_url": "/?source=pwa",
  "scope": "/",
  "display": "standalone",
  "orientation": "any",
  "background_color": "#0e1116",
  "theme_color": "#0e1116",
  "lang": "id",
  "icons": [
    {"src": "/static/icon-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any"},
    {"src": "/static/icon-512.png", "sizes": "512x512", "type": "image/png", "purpose": "any"},
    {"src": "/static/icon-maskable.png", "sizes": "512x512", "type": "image/png", "purpose": "maskable"}
  ],
  "shortcuts": [
    {"name": "Dashboard", "url": "/", "icons": [{"src": "/static/icon-192.png", "sizes": "192x192"}]}
  ]
}`

const pwaSW = `// Go-Router service worker v__VER__
const CACHE = 'gr-__VER__';
const PRECACHE = ['/offline', '/static/style.css?v=__VER__', '/static/app.js?v=__VER__', '/static/icon-192.png'];
self.addEventListener('install', e => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(PRECACHE)).then(() => self.skipWaiting()));
});
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(ks => Promise.all(ks.filter(k => k !== CACHE).map(k => caches.delete(k)))).then(() => self.clients.claim()));
});
self.addEventListener('fetch', e => {
  const r = e.request, u = new URL(r.url);
  if (r.method !== 'GET' || u.origin !== location.origin) return;
  if (u.pathname.startsWith('/static/')) {
    e.respondWith(caches.match(r).then(hit => hit || fetch(r).then(res => {
      if (res.ok) { const cp = res.clone(); caches.open(CACHE).then(c => c.put(r, cp)); }
      return res;
    })));
    return;
  }
  if (r.mode === 'navigate') {
    e.respondWith(fetch(r).catch(() => caches.match('/offline')));
  }
});
`

const pwaOffline = `<!doctype html><html lang="id"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="theme-color" content="#0e1116"><title>Offline · Go-Router</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0e1116;color:#e6e8ee;font:16px system-ui,sans-serif;text-align:center;padding:24px}
img{width:72px;height:72px;border-radius:18px}h1{font-size:20px;margin:16px 0 6px}p{color:#9aa1b2;margin:0 0 20px}
button{background:#4f7cff;color:#fff;border:0;border-radius:10px;padding:12px 22px;font:inherit;font-weight:600}</style></head>
<body><div><img src="/static/icon-192.png" alt=""><h1>Server Go-Router tidak terjangkau</h1>
<p>Periksa koneksi internet HP atau pastikan server Go-Router menyala.</p>
<button onclick="location.reload()">Coba lagi</button></div>
<script>addEventListener('online',()=>location.reload())</script></body></html>`

func (s *Server) pwaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write([]byte(pwaManifest))
	})
	sw := strings.ReplaceAll(pwaSW, "__VER__", Version)
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		_, _ = w.Write([]byte(sw))
	})
	mux.HandleFunc("GET /offline", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(pwaOffline))
	})
}
