import { terminalView, closeTerminal } from './terminal.js';
import { dashboard } from './dashboard.js';
import { filesPage } from './files.js';
import { usersCard, changeOwn } from './users.js';
import { alertsPage } from './alerts.js';
import { serverCards, notices, appNote } from './server.js';
import { backupPage } from './backup.js';

// Toda a tela é montada com nós do DOM (nunca innerHTML), porque nomes de
// containers, discos e logs podem conter qualquer texto.
export { h, icon, btn, iconBtn, size, meter, gib, pct, uptime, toast, api, get, post, modal, confirmar, field, check, follow, head, refresh, getToken, act };

const ICONS = {
  grid: 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z',
  store: 'M4 9l1.5-5h13L20 9M4 9h16M5 9v11h14V9M10 20v-6h4v6',
  box: 'M12 3l8 4.5v9L12 21l-8-4.5v-9zM4 7.5l8 4.5 8-4.5M12 12v9',
  disk: 'M4 5h16v14H4zM4 14h16M8 16.5h.01M11 16.5h.01',
  usb: 'M8 9V4h8v5M6 9h12v7a5 5 0 01-5 5h-2a5 5 0 01-5-5zM10.500 6.500h.01M13.500 6.500h.01',
  gear: 'M4 7h10M18 7h2M4 17h2M10 17h10M16 5v4M8 15v4',
  film: 'M4 5h16v14H4zM10 9l5 3-5 3z',
  cloud: 'M7 18a4 4 0 01-.5-8 6 6 0 0111.500-1A4.500 4.500 0 0117.500 18z',
  folder: 'M3 6h6l2 2h10v11H3z',
  sync: 'M4 12a8 8 0 0114-5l2 2M20 4v5h-5M20 12a8 8 0 01-14 5l-2-2M4 20v-5h5',
  download: 'M12 4v11M7 11l5 5 5-5M5 20h14',
  home: 'M4 11l8-7 8 7M6 10v10h12V10',
  pulse: 'M3 12h4l3-7 4 14 3-7h4',
  shield: 'M12 3l8 3v6c0 5-4 8-8 9-4-1-8-4-8-9V6z',
  globe: 'M12 3a9 9 0 100 18 9 9 0 000-18zM3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18',
  flow: 'M4 9h5v6H4zM15 4h5v5h-5zM15 15h5v5h-5zM9 12h3M15 6.500h-3v11h3',
  git: 'M7 8v8M17 11c0 3-5 2-9 4M7 4a2 2 0 100 4 2 2 0 000-4zM7 16a2 2 0 100 4 2 2 0 000-4zM17 7a2 2 0 100 4 2 2 0 000-4z',
  file: 'M6 3h8l4 4v14H6zM14 3v4h4', image: 'M4 5h16v14H4zM4 16l5-5 4 4 2-2 5 5M15 9h.01', music: 'M9 18V6l10-2v12M9 18a2.500 2.500 0 11-5 0 2.500 2.500 0 015 0zM19 16a2.500 2.500 0 11-5 0 2.500 2.500 0 015 0z',
  archive: 'M4 4h16v5H4zM5 9v11h14V9M10 13h4', upload: 'M12 16V5M7 9l5-5 5 5M5 20h14', copy: 'M9 9h11v11H9zM5 15H4V4h11v1', cut: 'M6 9l12 9M6 15L18 6M6 4a2.500 2.500 0 100 5 2.500 2.500 0 000-5zM6 15a2.500 2.500 0 100 5 2.500 2.500 0 000-5z',
  search: 'M11 4a7 7 0 100 14 7 7 0 000-14zM16 16l5 5',
  pencil: 'M4 20l1-4L16 5l3 3L8 19zM14 7l3 3', info: 'M12 3a9 9 0 100 18 9 9 0 000-18zM12 11v5M12 8h.01', rows: 'M4 6h16M4 12h16M4 18h16', up: 'M12 19V5M6 11l6-6 6 6',
  share: 'M18 8a3 3 0 100-6 3 3 0 000 6zM6 15a3 3 0 100-6 3 3 0 000 6zM18 22a3 3 0 100-6 3 3 0 000 6zM8.600 13.500l6.800 4M15.400 6.500l-6.800 4', paste: 'M8 5H5v16h14V5h-3M9 3h6v4H9zM12 10v7M9 14l3 3 3-3',
  net: 'M4 4h16v10H4zM12 14v4M5 20h14M10 20a2 2 0 014 0',
  bell: 'M6 16V11a6 6 0 0112 0v5l2 2H4zM10 21h4',
  backup: 'M4 12a8 8 0 108-8 8 8 0 00-6.500 3.300M5 3.500V8h4.500M12 8v4.500l3 2',
  term: 'M4 5h16v14H4zM8 10l3 2.5L8 15M13 15h3',
  chip: 'M7 7h10v10H7zM10 3v4M14 3v4M10 17v4M14 17v4M3 10h4M3 14h4M17 10h4M17 14h4', ram: 'M3 7h18v9H3zM7 10v3M12 10v3M17 10v3M6 16v3M10 16v3M14 16v3M18 16v3',
  book: 'M12 6c-2-1.500-5-2-8-2v14c3 0 6 .5 8 2 2-1.500 5-2 8-2V4c-3 0-6 .5-8 2zM12 6v14', tv: 'M4 7h16v12H4zM8 3l4 4 4-4',
  lock: 'M6 11h12v9H6zM8 11V8a4 4 0 018 0v3', code: 'M8 7l-5 5 5 5M16 7l5 5-5 5', chat: 'M4 5h16v11H10l-5 4v-4H4z',
  play: 'M8 5l11 7-11 7z', stop: 'M7 7h10v10H7z', restart: 'M20 12a8 8 0 11-2.500-5.800M20 3v5h-5',
  power: 'M12 3v8M7 6a8 8 0 1010 0',
  trash: 'M5 7h14M9 7V4h6v3M7 7l1 13h8l1-13', logs: 'M5 6h14M5 10h14M5 14h9M5 18h9', more: 'M5 12h.01M12 12h.01M19 12h.01', plus: 'M12 5v14M5 12h14',
};

const app = document.getElementById('app');

function h(tag, props = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'class') e.className = v;
    else if (k === 'style') Object.assign(e.style, v);
    else if (k === 'value') e.value = v;
    else e.setAttribute(k, v === true ? '' : v);
  }
  e.append(...kids.flat(9).filter((x) => x !== null && x !== undefined && x !== false));
  return e;
}
function svg(cls, viewBox, d, extra = {}) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('class', cls); s.setAttribute('viewBox', viewBox); s.setAttribute('aria-hidden', 'true');
  for (const k in extra) s.setAttribute(k, extra[k]);
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', d); s.append(p); return s;
}
const icon = (n) => svg('i', '0 0 24 24', ICONS[n] || ICONS.box);
const btn = (text, onclick, cls = '', props = {}) => h('button', { type: 'button', class: 'btn ' + cls, onclick, ...props }, text);
const iconBtn = (name, label, onclick, cls = '') => h('button', { type: 'button', class: 'btn icon ' + cls, title: label, 'aria-label': label, onclick }, icon(name));

// Tamanhos em base 1000, como os fabricantes de discos anunciam.
function size(b) {
  const u = ['B', 'kB', 'MB', 'GB', 'TB', 'PB']; let i = 0;
  while (b >= 1000 && i < 5) { b /= 1000; i++; }
  return b.toLocaleString('pt-BR', { maximumFractionDigits: b < 10 && i ? 1 : 0 }) + ' ' + u[i];
}
const gib = (b) => (b / 2 ** 30).toLocaleString('pt-BR', { maximumFractionDigits: 1 }) + ' GiB';
const pct = (a, b) => (b ? Math.min(100, (a / b) * 100) : 0);
function uptime(s) {
  const d = Math.floor(s / 86400), hr = Math.floor(s / 3600) % 24, m = Math.floor(s / 60) % 60;
  return d ? `${d} d ${hr} h` : hr ? `${hr} h ${m} min` : `${m} min`;
}
const meter = (v, label) => h('div', { class: 'meter' + (v > 90 ? ' hot' : ''), role: 'meter', 'aria-label': label, 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-valuenow': Math.round(v) }, h('i', { style: { width: v + '%' } }));

function toast(msg) {
  const t = h('div', {}, msg);
  document.getElementById('toasts').append(t);
  setTimeout(() => t.remove(), 6000);
}

// ---- API ----
let token = localStorage.getItem('painel-token');
function getToken() { return token; }
let me = {}; // conta Linux da sessão: user, home, admin (sudo) e docker
const headers = () => ({ ...(token && { Authorization: 'Bearer ' + token }), 'Content-Type': 'application/json' });
function expired() { setToken(null); start(); }
function setToken(t) { token = t; if (!t) closeTerminal(); if (t) localStorage.setItem('painel-token', t); else localStorage.removeItem('painel-token'); }
async function api(method, path, body) {
  let r;
  try {
    r = await fetch('/api/' + path, { method, headers: headers(), body: body && JSON.stringify(body) });
  } catch { throw new Error('sem conexão com o painel'); }
  const v = await r.json().catch(() => ({}));
  if (r.status === 401) { expired(); throw new Error(v.error); }
  if (!r.ok) throw new Error(v.error || 'erro ' + r.status);
  return v;
}
const get = (p) => api('GET', p), post = (p, b) => api('POST', p, b);
// Trava o botão enquanto a ação roda e mostra o erro, se houver.
function act(fn, done) {
  return async (ev) => {
    const b = ev?.currentTarget; if (b) b.disabled = true;
    try { await fn(); if (done) toast(done); refresh(); } catch (e) { toast(e.message); } finally { if (b) b.disabled = false; }
  };
}

// ---- janelas ----
function modal({ title, body, action, danger, onsubmit, wide, cancel = 'Cancelar' }) {
  const err = h('p', { class: 'note bad', role: 'alert', hidden: true });
  const go = action && h('button', { class: 'btn main' + (danger ? ' danger' : '') }, action);
  const d = h('dialog', { class: wide ? 'wide' : '' }, h('form', {
    onsubmit: async (e) => {
      e.preventDefault(); if (!action) return d.close();
      go.disabled = true; err.hidden = true;
      try { await onsubmit(); d.close(); refresh(); } catch (x) { err.textContent = x.message; err.hidden = false; err.scrollIntoView({ block: 'nearest' }); } finally { go.disabled = false; }
    },
  }, h('h2', {}, title), body, err, h('footer', {}, btn(cancel, () => d.close()), go)));
  d.addEventListener('close', () => d.remove());
  document.getElementById('modals').append(d); d.showModal();
  return d;
}
const confirmar = (title, text, action, fn) => modal({ title, body: h('p', {}, text), action, danger: true, onsubmit: fn });

function field(label, props = {}, hint) {
  const input = h(props.tag || 'input', { autocomplete: 'off', ...props, tag: null }, props.options?.map((o) => h('option', { value: o[0] }, o[1])));
  input.removeAttribute('options');
  if (props.value !== undefined) input.value = props.value;
  return { input, el: h('label', { class: 'f' }, label, input, hint && h('small', {}, hint)) };
}
function check(label, on = true) {
  const input = h('input', { type: 'checkbox' }); input.checked = on;
  return { input, el: h('label', { class: 'c' }, input, h('span', {}, label)) };
}

// Acompanha uma tarefa longa. Fechar a janela não interrompe a tarefa.
function follow({ job }, okText, after) {
  const pre = h('pre'), st = h('p', { role: 'status' }, 'Em andamento. Você pode fechar esta janela, a tarefa continua.');
  let open = true;
  const d = modal({ title: 'Acompanhar tarefa', wide: true, body: h('div', { class: 'stack' }, st, pre), cancel: 'Fechar' });
  d.addEventListener('close', () => { open = false; });
  (async () => {
    for (let fails = 0; ;) {
      let j;
      try { j = await get('jobs/' + job); fails = 0; } catch (e) { if (++fails > 4 || !token) { st.textContent = e.message; return; } }
      if (j) {
        d.querySelector('h2').textContent = j.title;
        const bottom = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
        if (pre.textContent !== j.output) { pre.textContent = j.output; if (bottom) pre.scrollTop = pre.scrollHeight; }
        if (j.state !== 'running') {
          const ok = j.state === 'ok';
          st.className = 'note' + (ok ? '' : ' bad'); st.textContent = ok ? okText : 'Não deu certo: ' + j.error;
          if (!open) toast(ok ? okText : `${j.title}: ${j.error}`);
          refresh(); after?.(ok, d); return;
        }
      }
      await new Promise((r) => setTimeout(r, 1000));
    }
  })();
}

// ---- telas ----
let route = 'inicio', timer, seq = 0, info = {};
const PAGES = {
  inicio: ['Início', 'grid', home, 5], loja: ['Loja', 'store', store, 0], docker: ['Docker', 'box', dockerPage, 6],
  arquivos: ['Arquivos', 'folder', filesPage, 0],
  discos: ['Discos', 'disk', disks, 10], backup: ['Backup', 'backup', backupPage, 5], terminal: ['Terminal', 'term', terminal, 0], ajustes: ['Ajustes', 'gear', settings, 0],
  avisos: ['Avisos', 'bell', alertsPage, 0], // aberta por Ajustes
};
// Loja e Docker só aparecem para quem tem acesso ao Docker no servidor; Backup e Avisos, para administradores.
const allowed = (k) => !!PAGES[k] && (me.admin || !['backup', 'avisos'].includes(k)) && (me.docker || !['loja', 'docker'].includes(k));
const view = h('main', { tabindex: '-1' });

function shell() {
  const nav = h('nav', { 'aria-label': 'Principal' }, h('div', { class: 'brand' }, h('img', { src: 'icon.svg', alt: '' }), 'Painel Linux'),
    Object.entries(PAGES).filter(([k]) => k !== 'avisos' && allowed(k)).map(([k, p]) => h('button', { type: 'button', class: k === 'ajustes' ? 'end' : '', 'data-k': k, onclick: () => { location.hash = k; } }, icon(p[1]), p[0])));
  app.replaceChildren(h('div', { class: 'shell' }, nav, view));
}
function go() {
  const k = location.hash.slice(1).split('/')[0]; route = allowed(k) ? k : 'inicio';
  document.querySelectorAll('nav button').forEach((b) => (b.dataset.k === (route === 'avisos' ? 'ajustes' : route) ? b.setAttribute('aria-current', 'page') : b.removeAttribute('aria-current')));
  document.title = PAGES[route][0] + ' · Painel Linux';
  view.replaceChildren(h('p', { class: 'muted' }, 'Carregando…')); refresh(); scrollTo(0, 0);
}
const FOCUS = 'a,button,input,[tabindex]';
async function refresh() {
  if (!token) return;
  clearTimeout(timer); const mine = ++seq, [, , draw, secs] = PAGES[route];
  let nodes;
  try { nodes = await draw(); } catch (e) { nodes = [h('div', { class: 'note bad' }, e.message, ' ', btn('Tentar de novo', refresh))]; }
  if (mine !== seq || !token) return;
  // Mantém o foco do teclado quando a tela é redesenhada sozinha.
  const f = document.activeElement, idx = view.contains(f) ? [...view.querySelectorAll(FOCUS)].indexOf(f) : -1;
  const next = nodes.flat(9).filter(Boolean);
  // O dashboard é sempre o mesmo nó: tirá-lo da tela fecharia o gráfico que a pessoa está lendo.
  if (view.firstChild === next[0]) { while (view.childNodes.length > 1) view.lastChild.remove(); view.append(...next.slice(1)); } else view.replaceChildren(...next);
  if (idx >= 0) view.querySelectorAll(FOCUS)[idx]?.focus({ preventScroll: true });
  if (secs) timer = setTimeout(function tick() { if (document.hidden) timer = setTimeout(tick, 2000); else refresh(); }, secs * 1000);
}
const head = (title, sub, ...right) => h('div', { class: 'head row between' }, h('div', {}, h('h1', {}, title), sub && h('p', { class: 'muted' }, sub)), h('div', { class: 'row' }, right));

const HUES = ['#7c4dbe', '#0a7cc4', '#2f9e6b', '#c9553d', '#b0772a', '#d6456b', '#1387a8'];
function tile(name, meta = {}, small) {
  let n = 0; for (const c of name) n = (n * 31 + c.charCodeAt(0)) >>> 0;
  const color = /^#[0-9a-f]{6}$/i.test(meta.color) ? meta.color : HUES[n % HUES.length];
  return h('div', { class: 'tile' + (small ? ' s' : ''), style: { background: color }, 'aria-hidden': 'true' }, ICONS[meta.icon] ? icon(meta.icon) : (meta.title || name)[0].toUpperCase());
}
const appURL = (port, path = '') => `http://${location.hostname}:${port}${path}`;

function appState(a, cs) {
  const mine = cs.filter((c) => c.project === a.name), on = mine.filter((c) => c.state === 'running').length;
  if (a.busy) return ['busy', 'Trabalhando…', on];
  if (mine.some((c) => c.state === 'restarting')) return ['err', 'Reiniciando com erro', on];
  if (!on) return ['', 'Parado', on];
  return on < mine.length ? ['busy', `${on} de ${mine.length} ligados`, on] : ['on', 'Ligado', on];
}

async function home() {
  const [sys, cs, apps, ds, up, warn] = await Promise.all([get('system'), me.docker ? get('docker/containers').catch((e) => e) : [], me.docker ? get('apps') : [], get('storage').catch(() => []),
    me.docker ? get('updates/apps').catch(() => ({ apps: {} })) : { apps: {} }, me.admin ? notices() : null]);
  const list = Array.isArray(cs) ? cs : [], names = new Set(apps.map((a) => a.name)), others = list.filter((c) => !names.has(c.project) && c.ports.some((p) => p.type === 'tcp'));
  const card = (name, meta, st, port, more, fresh) => h('div', { class: 'card app' + (st[2] ? '' : ' off') }, tile(name, meta),
    port && st[2] ? h('a', { class: 'open cut', href: appURL(port, meta.path), target: '_blank', rel: 'noopener' }, meta.title || name) : h('b', { class: 'cut' }, meta.title || name),
    h('span', { class: 'state ' + st[0] }, st[1]), fresh && h('span', { class: 'pill sys' }, 'Versão nova'), h('div', { class: 'more' }, more));
  return [dashboard(sys, ds), warn,
    h('div', { class: 'stack' }, h('div', { class: 'row between' }, h('h2', { class: 'sec' }, 'Aplicativos'), me.docker && btn([icon('plus'), 'Adicionar'], () => { location.hash = 'loja'; })),
      !Array.isArray(cs) && h('p', { class: 'note bad' }, cs.message),
      !me.docker ? h('div', { class: 'card empty' }, h('h2', {}, 'Sem acesso ao Docker'), h('p', { class: 'muted' }, `O usuário ${me.user} não está no grupo docker nem tem sudo neste servidor.`))
        : apps.length + others.length === 0
        ? h('div', { class: 'card empty' }, h('h2', {}, 'Nenhum aplicativo ainda'), h('p', { class: 'muted' }, 'Instale o primeiro pela loja ou cole um docker-compose seu.'), btn('Abrir a loja', () => { location.hash = 'loja'; }, 'main'))
        : h('div', { class: 'apps' },
          apps.map((a) => card(a.name, a.meta, appState(a, list), a.meta.port, iconBtn('more', 'Opções de ' + (a.meta.title || a.name), () => manage(a.name)), up.apps[a.name]?.available)),
          others.map((c) => card(c.name, {}, c.state === 'running' ? ['on', 'Ligado', 1] : ['', 'Parado', 0], c.ports.find((p) => p.type === 'tcp').public, iconBtn('more', 'Opções de ' + c.name, () => { location.hash = 'docker'; })))))];
}

async function manage(name) {
  let a, cs, up;
  try { [a, cs, up] = await Promise.all([get('apps/' + name), get('docker/containers'), get('updates/apps')]); } catch (e) { return toast(e.message); }
  const mine = cs.filter((c) => c.project === name), on = mine.some((c) => c.state === 'running');
  const run = (label, action, ok) => btn(label, async () => { try { const j = await post(`apps/${name}/${action}`); d.close(); follow(j, ok); } catch (e) { toast(e.message); } });
  const title = a.meta.title || name;
  const d = modal({
    title, cancel: 'Fechar', body: h('div', { class: 'stack' }, a.meta.note && h('p', { class: 'note' }, a.meta.note), appNote(up.apps[name]),
      h('div', { class: 'row' }, on && a.meta.port > 0 && h('a', { class: 'btn main', href: appURL(a.meta.port, a.meta.path), target: '_blank', rel: 'noopener' }, 'Abrir'),
        on ? [run('Parar', 'stop', 'Aplicativo parado.'), run('Reiniciar', 'restart', 'Aplicativo reiniciado.')] : run('Ligar', 'start', 'Aplicativo ligado.'), run('Atualizar', 'update', 'Aplicativo atualizado.')),
      h('div', {}, mine.map((c) => h('div', { class: 'item' }, h('div', {}, h('b', {}, c.name), h('div', { class: 'facts' }, h('span', { class: 'state ' + (c.state === 'running' ? 'on' : '') }, c.status))), btn('Ver logs', () => logs(c))))),
      a.meta.data && h('p', { class: 'small muted' }, 'Dados em ', h('code', {}, a.meta.data)),
      h('div', { class: 'row' }, btn('Editar docker-compose', () => { d.close(); editApp(a); }),
        btn('Desinstalar', () => { d.close(); confirmar(`Desinstalar ${title}?`, `Os containers serão removidos. Os dados${a.meta.data ? ' em ' + a.meta.data : ' e volumes'} continuam no servidor.`, 'Desinstalar', async () => follow(await api('DELETE', 'apps/' + name), 'Aplicativo removido. Os dados foram mantidos.')); }, 'danger'))),
  });
}
function editApp(a) {
  const y = field('docker-compose.yml', { tag: 'textarea', value: a.yaml, spellcheck: 'false' }, 'O arquivo é conferido antes de ser aplicado. A versão atual fica guardada como docker-compose.yml.anterior.');
  modal({ title: 'Editar ' + (a.meta.title || a.name), wide: true, body: y.el, action: 'Salvar e aplicar', onsubmit: async () => follow(await api('PUT', 'apps/' + a.name, { yaml: y.input.value }), 'Alterações aplicadas.') });
}
async function logs(c) {
  const pre = h('pre', { tabindex: '0' }, 'Carregando…');
  const load = async () => { try { pre.textContent = (await get(`docker/containers/${c.id}/logs`)).logs.replace(/\x1b\[[0-9;?]*[A-Za-z]/g, '') || '(sem logs)'; pre.scrollTop = pre.scrollHeight; } catch (e) { pre.textContent = e.message; } };
  modal({ title: 'Logs de ' + c.name, wide: true, cancel: 'Fechar', body: h('div', { class: 'stack' }, pre, h('div', {}, btn('Atualizar', load))) });
  load();
}

// ---- loja ----
let query = '', category = '';
const plain = (s) => s.normalize('NFD').replace(/[\u0300-\u036f]/g, '').toLowerCase();
async function store() {
  const [apps, cat, sys] = await Promise.all([get('apps'), get('catalog'), get('system')]); info = sys;
  const cats = [...new Set(cat.apps.map((c) => c.category))].sort((a, b) => a.localeCompare(b));
  if (!cats.includes(category)) category = '';
  const box = h('div', { class: 'store' }), chips = h('div', { class: 'row', role: 'group', 'aria-label': 'Categorias', style: { gap: '6px' } });
  const draw = () => {
    [...chips.children].forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.c === category)));
    const q = plain(query), found = cat.apps.filter((c) => (!category || c.category === category) && plain(`${c.title} ${c.category} ${c.desc}`).includes(q));
    box.replaceChildren(...(found.length ? found.map((c) => {
      const has = apps.some((a) => a.name === c.id), fits = c.arch.includes(info.arch);
      return h('div', { class: 'card offer' }, tile(c.id, c, true), h('div', {}, h('h3', {}, c.title), h('p', { class: 'small muted' }, c.category)), h('p', { style: { gridColumn: '1 / -1' } }, c.desc),
        h('div', { style: { gridColumn: '1 / -1' } }, btn(has ? 'Instalado' : fits ? 'Instalar' : 'Sem versão para este processador', () => installCatalog(c), '', { disabled: has || !fits })));
    }) : [h('p', { class: 'muted' }, 'Nada encontrado. Você pode usar um docker-compose próprio.')]));
  };
  chips.append(...['', ...cats].map((c) => btn(c || 'Todos', () => { category = c; draw(); }, 'chip', { 'data-c': c })));
  draw();
  const when = cat.updated && new Date(cat.updated).toLocaleString('pt-BR', { dateStyle: 'short', timeStyle: 'short' });
  const origin = !cat.remote ? 'Lista que veio com o painel.' : cat.error ? `Não consegui falar com o GitHub. Mostrando a lista ${when ? 'de ' + when : 'que veio com o painel'}.` : when ? `Lista conferida no GitHub em ${when}.` : 'Buscando a lista no GitHub.';
  return [head('Loja', `${cat.apps.length} aplicativos, ou use o seu docker-compose.`, btn([icon('plus'), 'Usar meu docker-compose'], installCustom)),
    h('div', { class: 'stack', style: { marginBottom: '18px' } },
      h('input', { type: 'search', placeholder: 'Buscar aplicativo', 'aria-label': 'Buscar aplicativo', value: query, style: { maxWidth: '360px' }, oninput: (e) => { query = e.target.value; draw(); } }), chips), box,
    h('div', { class: 'row small muted', style: { marginTop: '18px' } }, h('span', {}, origin), cat.remote && btn('Atualizar lista', act(() => post('catalog/refresh'), 'Lista atualizada')))];
}
const slashPath = (v) => { v = v.trim().replace(/\/+$/, ''); if (!/^\/[^\s:"'\\$]+$/.test(v)) throw new Error('use uma pasta começando com /, sem espaços, aspas, dois-pontos ou $'); return v; };
async function installCatalog(c) {
  const fixed = !c.yaml.includes('{{PORT}}'), hasData = c.yaml.includes('{{DATA}}');
  let free = c.port, ds = [];
  try { if (!fixed && c.port) free = (await get('ports/free?start=' + c.port)).port; ds = await get('storage'); } catch { /* usa o padrão */ }
  const mounts = ds.flatMap((d) => d.parts).flatMap((p) => p.mounts).filter((m) => /^\/(mnt|media)\//.test(m));
  const port = field('Porta de acesso', { type: 'number', min: 1, max: 65535, value: free, required: true, disabled: fixed }, free !== c.port ? `A porta padrão ${c.port} está ocupada, sugerimos ${free}.` : null);
  const data = field('Pasta dos dados', { value: '/srv/painel/' + c.id, required: true }, 'Configurações e banco de dados do aplicativo.');
  const media = c.media && field('Pasta dos seus arquivos', { value: mounts[0] || '/srv/painel/arquivos', required: true, list: 'pastas' }, mounts.length ? 'Discos montados: ' + mounts.join(', ') : 'Pode ser a pasta de um disco montado, como /mnt/filmes.');
  const extra = (c.fields || []).map((f) => ({ key: f.key, ...field(f.label + (f.optional ? ' (opcional)' : ''), { ...(f.options ? { tag: 'select', options: f.options } : { type: f.type === 'password' ? 'password' : 'text', spellcheck: 'false', autocomplete: f.type === 'password' ? 'new-password' : 'off' }), value: f.value || f.options?.[0][0] || '', required: !f.optional }, f.hint) }));
  // Os campos entram no yaml entre aspas duplas, e o Compose trata $ como variável.
  const quoted = (v) => JSON.stringify(v.trim()).slice(1, -1).replaceAll('$', '$$$$');
  const secret = [...crypto.getRandomValues(new Uint8Array(18))].map((b) => b.toString(16).padStart(2, '0')).join('');
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || 'America/Sao_Paulo';
  const build = () => { const v = { PORT: port.input.value, DATA: hasData ? slashPath(data.input.value) : '', MEDIA: media ? slashPath(media.input.value) : '', SECRET: secret, TZ: tz, ...Object.fromEntries(extra.map((f) => [f.key, quoted(f.input.value)])) }; return c.yaml.replace(/{{(\w+)}}/g, (_, k) => v[k]); };
  const yaml = h('textarea', { spellcheck: 'false', 'aria-label': 'docker-compose.yml' }); let touched = false; yaml.addEventListener('input', () => { touched = true; });
  const sync = () => { if (!touched) try { yaml.value = build(); } catch { /* campo incompleto */ } };
  [port, data, media, ...extra].filter(Boolean).forEach((f) => f.input.addEventListener('input', () => { touched = false; sync(); })); sync();
  modal({
    title: 'Instalar ' + c.title, action: 'Instalar', body: h('div', { class: 'stack' }, c.note && h('p', { class: 'note' }, c.note), extra.map((f) => f.el), c.port > 0 && port.el, hasData && data.el, media?.el, h('details', {}, h('summary', {}, 'Avançado: ver e editar o docker-compose'), yaml)),
    onsubmit: async () => {
      if (!touched) yaml.value = build();
      const meta = { title: c.title, icon: c.icon, color: c.color, note: c.note, port: c.port && +port.input.value, path: c.path, data: hasData ? slashPath(data.input.value) : '' };
      follow(await post('apps', { name: c.id, yaml: yaml.value, meta }), c.title + ' instalado. ' + (c.port ? 'Alguns aplicativos levam um minuto para abrir.' : 'Ele não tem tela: confira os logs para ver se está funcionando.'));
    },
  });
}
function installCustom() {
  const name = field('Nome', { required: true, pattern: '[a-z0-9][a-z0-9_\\-]*', maxlength: 41, placeholder: 'meu-app' }, 'Letras minúsculas, números, - e _.');
  const port = field('Porta da interface web (opcional)', { type: 'number', min: 1, max: 65535 }, 'Usada no botão Abrir.');
  const y = field('docker-compose.yml', { tag: 'textarea', required: true, spellcheck: 'false', placeholder: 'services:\n  app:\n    image: nginx:alpine\n    ports:\n      - "8090:80"' });
  modal({ title: 'Usar meu docker-compose', wide: true, action: 'Instalar', body: h('div', { class: 'stack' }, name.el, port.el, y.el), onsubmit: async () => follow(await post('apps', { name: name.input.value, yaml: y.input.value, meta: { title: name.input.value, port: +port.input.value } }), 'Aplicativo instalado.') });
}

// ---- docker ----
let tab = 'containers';
async function dockerPage() {
  const inf = await get('docker/info');
  const tabs = h('div', { class: 'tabs', role: 'tablist' }, [['containers', 'Containers'], ['images', 'Imagens'], ['volumes', 'Volumes']].map(([k, t]) => h('button', { type: 'button', role: 'tab', 'aria-selected': String(tab === k), onclick: () => { tab = k; refresh(); } }, t)));
  return [head('Docker', `Versão ${inf.version}, ${inf.running} de ${inf.containers} containers ligados`), !inf.compose && h('p', { class: 'note warn' }, 'O Docker Compose não foi encontrado. Sem ele não é possível instalar aplicativos.'), tabs, await { containers, images, volumes }[tab]()];
}
const nothing = (t) => h('div', { class: 'card empty muted' }, t);
async function containers() {
  const [cs, st] = await Promise.all([get('docker/containers'), get('docker/stats').catch(() => ({}))]);
  if (!cs.length) return nothing('Nenhum container neste servidor.');
  const on = (c) => c.state === 'running', STATES = { running: 'Ligado', exited: 'Parado', created: 'Criado', restarting: 'Reiniciando', paused: 'Pausado', dead: 'Com falha', removing: 'Removendo' };
  return h('div', { class: 'card list' }, cs.sort((a, b) => on(b) - on(a) || a.name.localeCompare(b.name)).map((c) => h('div', { class: 'item' },
    h('div', { class: 'grow' }, h('div', { class: 'row' }, h('b', { class: 'wrap' }, c.name), h('span', { class: 'state ' + (on(c) ? 'on' : ['restarting', 'dead'].includes(c.state) ? 'err' : ''), title: c.status }, STATES[c.state] || c.state), c.project && c.project !== c.name && h('span', { class: 'pill' }, c.project)),
      h('div', { class: 'facts' }, h('span', { class: 'wrap' }, c.image), st[c.id] && h('span', { class: 'num' }, `CPU ${st[c.id].cpu.toFixed(1)}%, memória ${size(st[c.id].mem)}`),
        c.ports.map((p) => (p.type === 'tcp' && on(c) ? h('a', { href: appURL(p.public), target: '_blank', rel: 'noopener' }, 'porta ' + p.public) : h('span', {}, `porta ${p.public}/${p.type}`))))),
    h('div', { class: 'row', style: { gap: '2px' } },
      on(c) ? [iconBtn('stop', 'Parar ' + c.name, act(() => post(`docker/containers/${c.id}/stop`), c.name + ' parado')), iconBtn('restart', 'Reiniciar ' + c.name, act(() => post(`docker/containers/${c.id}/restart`), c.name + ' reiniciado'))]
        : iconBtn('play', 'Ligar ' + c.name, act(() => post(`docker/containers/${c.id}/start`), c.name + ' ligado')),
      iconBtn('logs', 'Logs de ' + c.name, () => logs(c)),
      iconBtn('trash', 'Remover ' + c.name, () => confirmar(`Remover o container ${c.name}?`, 'Os volumes e pastas ligados a ele são mantidos. O que foi gravado só dentro do container será perdido.', 'Remover', () => api('DELETE', 'docker/containers/' + c.id)), 'danger')))));
}
async function images() {
  const [im, cs] = await Promise.all([get('docker/images'), get('docker/containers')]), used = new Set(cs.map((c) => c.imageId));
  const pull = () => { const f = field('Imagem', { required: true, placeholder: 'nginx:alpine' }); modal({ title: 'Baixar imagem', body: f.el, action: 'Baixar', onsubmit: async () => follow(await post('docker/images/pull', { image: f.input.value }), 'Imagem baixada.') }); };
  const prune = () => confirmar('Remover todas as imagens sem uso?', 'Imagens que nenhum container usa serão apagadas. Elas podem ser baixadas de novo.', 'Remover', async () => { const r = await post('docker/images/prune'); toast(size(r.reclaimed) + ' liberados'); });
  const label = (i) => i.tags[0] || (i.digests?.[0] || i.id).split('@')[0].slice(0, 40);
  return h('div', { class: 'stack' }, h('div', { class: 'row' }, btn('Baixar imagem', pull), btn('Limpar imagens sem uso', prune)),
    im.length ? h('div', { class: 'card list' }, im.sort((a, b) => b.size - a.size).map((i) => h('div', { class: 'item' }, h('div', {}, h('b', { class: 'wrap' }, label(i)), h('div', { class: 'facts' }, h('span', { class: 'num' }, size(i.size)), h('span', {}, used.has(i.id) ? 'em uso' : 'sem uso'), i.tags.slice(1).map((t) => h('span', {}, t)))),
      !used.has(i.id) && iconBtn('trash', 'Remover ' + label(i), act(() => api('DELETE', 'docker/images?ref=' + encodeURIComponent(i.tags.length === 1 ? i.tags[0] : i.id)), 'Imagem removida'), 'danger')))) : nothing('Nenhuma imagem baixada.'));
}
async function volumes() {
  const [vs, cs] = await Promise.all([get('docker/volumes'), get('docker/containers')]), users = (v) => cs.filter((c) => c.volumes.includes(v)).map((c) => c.name);
  if (!vs.length) return nothing('Nenhum volume criado.');
  return h('div', { class: 'card list' }, vs.map((v) => { const u = users(v.name); return h('div', { class: 'item' }, h('div', {}, h('b', { class: 'wrap' }, v.name), h('div', { class: 'facts' }, h('span', {}, u.length ? 'usado por ' + u.join(', ') : 'sem uso'), h('span', { class: 'wrap' }, v.path))),
    !u.length && iconBtn('trash', 'Apagar ' + v.name, () => confirmar(`Apagar o volume ${v.name}?`, 'Todos os dados guardados nele serão apagados para sempre.', 'Apagar', () => api('DELETE', 'docker/volumes/' + v.name)), 'danger')); }));
}

// ---- discos ----
async function disks() {
  const [ds, gone] = await Promise.all([get('storage'), get('storage/absent')]);
  taken = new Set([...gone.map((g) => g.dir), ...ds.flatMap((d) => d.parts.flatMap((p) => p.mounts))]);
  // Os HDs de uma baia dividem a mesma porta USB e aparecem juntos.
  const ports = [...new Set(ds.filter((d) => d.external && d.port).map((d) => d.port))].filter((p) => ds.filter((d) => d.port === p).length > 1);
  const bay = (port) => {
    const list = ds.filter((d) => d.port === port);
    return h('div', { class: 'stack' }, h('div', { class: 'row between' }, h('b', {}, `${list.length} discos na mesma porta USB`),
      me.admin && !list.some((d) => d.locked) && btn('Ejetar todos', () => confirmar('Ejetar todos os discos desta porta?', `Serão desligados: ${list.map(where).join('; ')}.`, 'Ejetar todos', async () => { await post('storage/eject', { disk: list[0].name, id: list[0].id, all: true }); toast('Pode desconectar'); }))), list.map(diskCard));
  };
  const outside = ds.filter((d) => d.external), alone = outside.filter((d) => !ports.includes(d.port));
  const group = (title, list, empty) => h('section', { class: 'stack', style: { marginBottom: '28px' } }, h('h2', {}, title), list.length ? list.map(diskCard) : h('p', { class: 'muted' }, empty));
  return [head('Discos', me.admin ? 'Monte, formate e acompanhe os discos do servidor.' : `Só para consulta: ${me.user} não tem sudo neste servidor.`, btn('Procurar discos', act(() => me.admin && post('storage/rescan'), 'Lista de discos atualizada'))), group('Internos', ds.filter((d) => !d.external), 'Nenhum disco interno encontrado.'), h('section', { class: 'stack', style: { marginBottom: '28px' } }, h('h2', {}, 'Externos'), ports.map(bay), alone.map(diskCard), !outside.length && h('p', { class: 'muted' }, 'Nenhum disco externo. Conecte um disco USB e ele aparece aqui em alguns segundos.')),
    gone.length > 0 && h('section', { class: 'stack' }, h('h2', {}, 'Desconectados'), h('div', { class: 'card' }, h('p', { class: 'small muted' }, 'Quando voltarem, serão montados sozinhos nas mesmas pastas.'), gone.map((g) => h('div', { class: 'item' }, h('div', {}, h('b', { class: 'wrap' }, g.dir), h('div', { class: 'facts' }, h('span', {}, g.released ? 'ejetado ou desmontado' : 'desconectado ou sem resposta'))),
      me.admin && g.managed && btn('Esquecer', () => confirmar(`Esquecer o disco de ${g.dir}?`, 'Ele deixa de ser montado sozinho. Os arquivos dele não são apagados.', 'Esquecer', () => post('storage/forget', { uuid: g.uuid })))))))];
}
let taken = new Set(); // pastas de discos, inclusive dos desconectados
function freeName(base) {
  const ok = (n) => !taken.has('/mnt/' + n);
  if (ok(base)) return base;
  let i = 2; while (!ok(base + i)) i++;
  return base + i;
}
const where = (d) => `${d.parts.flatMap((p) => p.mounts)[0] || d.parts.map((p) => p.label).find(Boolean) || d.name} (${size(d.size)})`;
const EMPTY = { mute: 'Partições desconhecidas.', checking: 'Lendo o disco… Toque em Procurar discos daqui a alguns segundos.', unknown: 'Este disco tem conteúdo que o painel não reconhece. Formatar apaga esse conteúdo.' };
function diskCard(d) {
  const kind = d.tran === 'nvme' ? 'SSD NVMe' : d.tran === 'usb' ? 'USB' : d.ssd ? 'SSD' : 'HD';
  return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('div', { class: 'row', style: { flexWrap: 'nowrap', minWidth: 0 } }, h('div', { class: 'tile s', style: { background: d.external ? '#b0772a' : '#3c6f86' } }, icon(d.external ? 'usb' : 'disk')),
    h('div', { style: { minWidth: 0 } }, h('h3', { class: 'wrap' }, d.model || 'Disco ' + d.name), h('div', { class: 'facts' }, h('span', { class: 'num' }, size(d.size)), h('span', {}, kind), h('span', {}, d.name), d.ro && h('span', {}, 'somente leitura')))),
  h('div', { class: 'row' }, d.system && h('span', { class: 'pill sys' }, 'Sistema'), me.admin && btn('Saúde', () => smart(d)), me.admin && d.tran === 'usb' && !d.locked && btn('Ejetar', act(() => post('storage/eject', { disk: d.name, id: d.id }), 'Pode desconectar o disco')), me.admin && !d.locked && !d.ro && !['mute', 'checking'].includes(d.content) && btn('Formatar', () => format(d), 'danger'))),
  d.locked && h('p', { class: 'small muted', style: { marginTop: '10px' } }, `Protegido contra formatação: ${d.locked}.`),
  d.content === 'mute' && h('p', { class: 'note bad', style: { marginTop: '10px' } }, 'Este disco aparece, mas não responde à leitura. Isso não quer dizer que esteja vazio: os arquivos podem estar intactos. Confira o cabo, a energia e a porta USB, e toque em Procurar discos.'),
  h('div', { style: { marginTop: '10px' } }, d.parts.length ? d.parts.map((p) => part(d, p)) : h('p', { class: 'muted' }, EMPTY[d.content] ?? 'Sem partições.' + (me.admin ? ' Formate para começar a usar.' : ''))));
}
function part(d, p) {
  const at = p.mounts.join(', ');
  return h('div', { class: 'item' }, h('div', { class: 'stack', style: { gap: '6px' } }, h('div', { class: 'row' }, h('b', { class: 'wrap' }, p.label || p.name), h('span', { class: 'facts' }, h('span', {}, p.fstype || 'sem formato'), h('span', { class: 'num' }, size(p.size)), at === '[SWAP]' ? h('span', {}, 'memória swap') : h('span', { class: 'wrap' }, at ? 'em ' + at : 'não montado'), p.auto && h('span', {}, 'monta ao ligar'))),
    p.total > 0 && [meter(pct(p.used, p.used + p.free), 'Espaço usado'), h('span', { class: 'small muted num' }, `${size(p.used)} usados, ${size(p.free)} livres`)]),
  me.admin && h('div', { class: 'row' }, p.canMount && btn('Montar', () => mount(d, p), 'main'),
    p.canUnmount && p.uuid && (!p.auto || p.managed) && btn(p.auto ? 'Não montar ao ligar' : 'Montar ao ligar', act(() => post('storage/automount', { part: p.name, uuid: p.uuid, on: !p.auto }), 'Configuração salva')),
    p.canUnmount && btn('Desmontar', act(() => post('storage/unmount', { part: p.name, uuid: p.uuid }), 'Volume desmontado'))));
}
const slug = (s) => s.normalize('NFD').replace(/[^A-Za-z0-9_-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 40);
function mount(d, p) {
  const f = field('Nome da pasta', { value: freeName(slug(p.label) || 'hd'), required: true, pattern: '[A-Za-z0-9][A-Za-z0-9_\\-]*' }, 'O conteúdo do disco aparece em /mnt/ seguido deste nome.'), a = check('Montar sempre que o servidor ligar', true);
  modal({ title: `Montar ${p.label || p.name}`, body: h('div', { class: 'stack' }, f.el, a.el), action: 'Montar', onsubmit: async () => { const r = await post('storage/mount', { part: p.name, uuid: p.uuid, folder: f.input.value, auto: a.input.checked }); toast('Montado em ' + r.path); } });
}
function format(d) {
  const fs = field('Formato', { tag: 'select', options: [['ext4', 'ext4: melhor para ficar neste servidor'], ['exfat', 'exFAT: também abre no Windows e no Mac'], ['ntfs', 'NTFS: padrão do Windows']], value: 'ext4' });
  const label = field('Nome do disco', { required: true, maxlength: 11, pattern: '[A-Za-z0-9][A-Za-z0-9_\\-]*', value: freeName(d.external ? 'externo' : 'dados') }, 'Até 11 letras, sem acento nem espaço.');
  const conf = field(`Digite ${d.name} para confirmar`, { required: true, pattern: d.name.replace(/[^\w]/g, '\\$&') }), m = check('Montar depois de formatar e sempre que o servidor ligar', true);
  modal({
    title: 'Formatar disco', danger: true, action: 'Apagar tudo e formatar', body: h('div', { class: 'stack' },
      h('p', { class: 'note bad' }, `Tudo em ${d.model || d.name} (${size(d.size)}, ${d.name}${d.serial ? ', série ' + d.serial : ''}) será apagado para sempre${d.parts.length ? ': ' + d.parts.map((p) => p.label || p.name).join(', ') : ''}.`), fs.el, label.el, m.el, conf.el),
    onsubmit: async () => follow(await post('storage/format', { disk: d.name, confirm: conf.input.value, fs: fs.input.value, label: label.input.value, id: d.id, mount: m.input.checked }), 'Disco formatado.'),
  });
}
async function smart(d) {
  const box = h('div', { class: 'stack' }, 'Consultando o disco…');
  modal({ title: 'Saúde de ' + (d.model || d.name), body: box, cancel: 'Fechar' });
  try {
    const s = await get(`storage/${d.name}/smart`);
    if (!s.supported) return box.replaceChildren(h('p', {}, s.message));
    const bad = !s.passed, risk = s.realloc > 0 || s.pending > 0 || s.wear >= 90;
    const line = (k, v) => h('div', { class: 'row between' }, h('span', { class: 'muted' }, k), h('b', { class: 'num' }, v));
    box.replaceChildren(h('p', { class: 'note' + (bad ? ' bad' : risk ? ' warn' : '') }, bad ? 'O próprio disco avisa que está falhando. Copie seus dados agora.' : risk ? 'O disco funciona, mas tem sinais de desgaste. Mantenha um backup.' : 'O disco não relata problemas.'),
      s.model && line('Modelo do HD', s.model), s.serial && line('Número de série do HD', s.serial),
      s.temp > 0 && line('Temperatura', s.temp + ' °C'), s.hours > 0 && line('Tempo ligado', s.hours.toLocaleString('pt-BR') + ' horas'), d.tran === 'nvme' && line('Vida útil consumida', s.wear + '%'), d.tran !== 'nvme' && [line('Setores realocados', s.realloc), line('Setores pendentes', s.pending)].flat());
    [...box.childNodes].forEach((n) => n.nodeType === 3 && n.remove());
  } catch (e) { box.replaceChildren(h('p', { class: 'note bad' }, e.message)); }
}

// ---- ajustes e acesso ----
const panelURL = (port) => `${location.protocol}//${location.hostname}${port === (location.protocol === 'https:' ? 443 : 80) ? '' : ':' + port}/`;
// Troca da porta do painel. O servidor atende nas duas portas até a nova ser
// aberta no navegador; sem isso, ele volta sozinho para a antiga.
function changePort(cur) {
  const f = field('Porta nova', { type: 'number', min: 1, max: 65535, required: true, value: cur.saved !== cur.port ? cur.port : cur.port === cur.default ? '' : cur.default }, 'Com a porta 80, o endereço fica sem número no final.');
  modal({
    title: 'Mudar a porta do painel', action: 'Continuar', body: h('div', { class: 'stack' }, h('p', {}, `Hoje o painel abre na porta ${cur.port}.`), f.el),
    onsubmit: async () => {
      const r = await post('port', { port: +f.input.value });
      if (r.done) return toast('Porta gravada.');
      confirmPort(cur.port, r);
    },
  });
}
function confirmPort(old, { port, code, seconds }) {
  const url = panelURL(port), st = h('p', { role: 'status' }, 'Abra o endereço novo para confirmar que ele funciona no seu aparelho:');
  const link = h('a', { class: 'btn main', href: `${url}#porta=${code}&${new URLSearchParams(PREFS.map((k) => [k, localStorage.getItem(k) ?? '']))}`, target: '_blank', rel: 'noopener' }, 'Abrir ' + url);
  const hint = h('p', { class: 'small muted' }, `Se ele não abrir, não se preocupe: sem a confirmação em ${Math.round(seconds / 60)} minutos, o painel continua só na porta ${old}.`);
  let open = true;
  const d = modal({ title: 'Falta confirmar a porta nova', cancel: 'Desistir', body: h('div', { class: 'stack' }, st, h('div', {}, link), hint) });
  const finish = (text, bad) => { open = false; st.className = 'note' + (bad ? ' bad' : ''); st.textContent = text; hint.remove(); d.querySelector('footer button').textContent = 'Fechar'; };
  d.addEventListener('close', () => { if (open) { open = false; api('DELETE', 'port').catch(() => {}); } });
  (async () => {
    for (const limit = Date.now() + (seconds + 15) * 1000; open && Date.now() < limit;) {
      await new Promise((r) => setTimeout(r, 1500));
      let s; try { s = await get('port'); } catch { continue; }
      if (!open) return;
      if (s.port === port) { link.href = url; return finish(`Pronto! O painel agora abre em ${url}. Atualize o seu favorito e feche esta janela antiga.`); }
      if (s.next !== port) { link.remove(); return finish(`A porta ${port} não foi confirmada, então o painel continua na porta ${old}. Confira se algum firewall bloqueia a porta ${port}.`, true); }
    }
    if (open) finish(`Perdi o contato com a porta ${old}. Se o endereço novo abriu, a troca deu certo.`);
  })();
}
// O navegador trata cada porta como outro site: a sessão e as preferências vêm junto.
const PREFS = ['painel-tema', 'painel-detalhes', 'painel-grade'];
async function arrive() {
  const m = location.hash.match(/^#porta=(\w+)&?(.*)$/);
  if (!m) return;
  history.replaceState(null, '', location.pathname + '#ajustes');
  try {
    setToken((await post('port/confirm', { code: m[1] })).token);
    const prefs = new URLSearchParams(m[2]);
    PREFS.forEach((k) => { if (prefs.get(k)) localStorage.setItem(k, prefs.get(k)); });
    painelTema.set(painelTema.get());
    toast(`Pronto! O painel agora abre em ${location.origin}. Atualize o seu favorito.`);
  } catch (e) { toast(e.message); }
}
async function settings() {
  const own = () => changeOwn(me.user, setToken);
  const [sys, st, port, users] = await Promise.all([get('system'), get('status'), get('port'), me.admin && usersCard(own)]), extra = me.admin ? await serverCards(sys.os) : null;
  const can = me.admin ? 'administrador: tudo no painel' : me.docker ? 'Docker e aplicativos; discos só para consulta' : 'consulta do sistema e dos discos';
  const line = (k, v) => h('div', { class: 'item' }, h('span', { class: 'muted' }, k), h('span', { class: 'wrap' }, v));
  const theme = field('Aparência', { tag: 'select', options: [['dark', 'Fundo escuro'], ['light', 'Fundo claro'], ['auto', 'Igual ao do aparelho']], value: painelTema.get(), onchange: (e) => painelTema.set(e.target.value) }, 'Vale só para este navegador.');
  return [head('Ajustes'), h('div', { class: 'stack', style: { maxWidth: '640px' } }, h('div', { class: 'card' }, theme.el), h('div', { class: 'card list' }, line('Usuário', me.user), line('Permissões', can), line('Senha', btn('Trocar a minha senha', own, 'slim'))),
    h('p', { class: 'small muted' }, 'A conta, a senha e as permissões são as do Linux.'), users,
    h('div', { class: 'card list' }, h('div', { class: 'item' }, h('span', { class: 'muted' }, 'Porta de acesso'), h('div', { class: 'row' }, h('span', { class: 'num' }, port.port), me.admin && btn('Mudar', () => changePort(port), 'slim')))),
    me.admin && h('div', { class: 'card list' }, h('div', { class: 'item' }, h('span', { class: 'muted' }, 'Avisos no celular'), btn([icon('bell'), 'Configurar'], () => { location.hash = 'avisos'; }, 'slim'))),
    port.saved !== port.port && h('p', { class: 'note warn' }, `A porta escolhida, ${port.saved}, estava ocupada por outro programa quando o painel iniciou. Por isso ele abriu na ${port.port}.`),
    extra,
    h('div', { class: 'card list' }, line('Servidor', sys.hostname), line('Sistema', sys.os), line('Kernel', `${sys.kernel} (${sys.arch})`), line('Endereços na rede', (sys.ips || []).join(', ') || 'nenhum'), line('Versão do painel', st.version)),
    h('div', { class: 'row' }, btn('Sair', async () => { await post('logout').catch(() => {}); setToken(null); start(); }))),
  ];
}
async function terminal() {
  return [head('Terminal', `Conectado ao servidor como ${me.user}.`), await terminalView({ h, btn, headers, expired })];
}
async function start() {
  clearTimeout(timer); document.querySelectorAll('dialog').forEach((d) => d.close());
  if (token) {
    try { me = await get('me'); } catch (e) {
      if (token) app.replaceChildren(h('div', { class: 'login' }, h('div', { class: 'card empty' }, h('p', {}, e.message), btn('Tentar de novo', start))));
      return;
    }
    shell(); go(); return;
  }
  const err = h('p', { class: 'note bad', role: 'alert', hidden: true });
  const user = field('Usuário', { required: true, autocomplete: 'username', autocapitalize: 'none', spellcheck: 'false', maxlength: 64 }), pw = field('Senha', { type: 'password', required: true, autocomplete: 'current-password' });
  const b = h('button', { class: 'btn main' }, 'Entrar');
  app.replaceChildren(h('div', { class: 'login' }, h('form', {
    class: 'card', onsubmit: async (e) => {
      e.preventDefault(); b.disabled = true; err.hidden = true;
      try { setToken((await post('login', { user: user.input.value, password: pw.input.value })).token); start(); } catch (x) { err.textContent = x.message; err.hidden = false; } finally { b.disabled = false; }
    },
  }, h('img', { src: 'icon.svg', alt: '' }), h('div', {}, h('h1', {}, 'Painel Linux'), h('p', { class: 'muted' }, 'Entre com o seu usuário e senha do Linux neste servidor.')), user.el, pw.el, err, b)));
  user.input.focus();
}
addEventListener('hashchange', () => token && go());
arrive().then(start);
