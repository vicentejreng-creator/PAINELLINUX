// Gerenciador de arquivos. O servidor age com o usuário do Linux que está
// logado, então a tela só mostra os erros de permissão que ele devolver.
import { h, icon, btn, iconBtn, size, meter, toast, api, get, post, modal, confirmar, field, check, follow, head, refresh, getToken } from './app.js';
import { networkDialog, networkUnits, mapDrive, removeUnit } from './network.js';

const KINDS = {
  image: ['image', '#0a7cc4', 'png jpg jpeg gif webp avif bmp ico svg'], video: ['film', '#d6456b', 'mp4 m4v webm ogv mov mkv'], audio: ['music', '#7c4dbe', 'mp3 ogg oga opus wav flac m4a aac'],
  pdf: ['file', '#c9553d', 'pdf'], zip: ['archive', '#b0772a', 'zip tar gz tgz bz2 xz zst 7z rar deb iso img'],
  text: ['file', '#56696c', 'txt md log csv tsv json yml yaml xml html htm css js ts py sh bash conf cfg ini env toml go c h cpp java php rb sql service rules list srt'],
};
const KIND = new Map(Object.entries(KINDS).flatMap(([k, v]) => v[2].split(' ').map((e) => [e, k])));
const kindOf = (e) => (e.type === 'dir' ? 'dir' : e.type !== 'file' ? 'other' : KIND.get(e.name.toLowerCase().split('.').pop()) || 'other');
const LOOK = (k) => (k === 'dir' ? ['folder', 'var(--accent)'] : KINDS[k] || ['file', '#56696c']);

let shares = [], units = [], account = '';
let places = null, home = '/', isAdmin = false, admin = false, who = null;
let cur = null, writable = false, entries = [], filter = '', limit = 500;
let sort = { by: 'name', up: true }, grid = localStorage.getItem('painel-grade') === '1', hidden = false;
let clip = null; // { paths, move, admin }
const picked = new Set();
let reveal = ''; // item a destacar quando a pasta dele abrir

const join = (dir, name) => (dir === '/' ? '/' : dir + '/') + name;
const parent = (p) => p.slice(0, p.lastIndexOf('/')) || '/';
const q = (o) => '?' + new URLSearchParams({ ...o, ...(admin && { admin: 1 }) });
const open = (p) => { const to = '#arquivos' + p.split('/').map(encodeURIComponent).join('/'); if (location.hash === to) refresh(); else location.hash = to; };
const date = (ms) => new Date(ms).toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', year: 'numeric', hour: '2-digit', minute: '2-digit' });
const count = (n) => (n === 1 ? '1 item' : `${n} itens`);
const rwx = (m) => [6, 3, 0].map((s) => ((m >> s) & 4 ? 'r' : '-') + ((m >> s) & 2 ? 'w' : '-') + ((m >> s) & 1 ? 'x' : '-')).join('');

function hashPath() {
  const h = location.hash.split('?')[0], i = h.indexOf('/');
  try { return i < 0 ? '' : decodeURIComponent(h.slice(i)); } catch { return ''; }
}
// Lixeira e busca ficam depois de um ?, que nos nomes de pastas vira %3F.
const hashQuery = () => new URLSearchParams(location.hash.split('?')[1] || '');
const searchURL = (dir, text, here) => '#arquivos' + dir.split('/').map(encodeURIComponent).join('/') + '?' + new URLSearchParams({ busca: text, ...(here && { aqui: 1 }) });

// Chamada quando uma unidade de rede entra, sai ou muda.
function netChanged(path) { places = null; if (path) open(path); else if (cur && units.some((u) => cur === u.dir || cur.startsWith(u.dir + '/'))) open(home); else refresh(); }
export async function filesPage() {
  // Outra pessoa pode ter entrado sem recarregar a página.
  if (who !== getToken()) { who = getToken(); places = null; admin = false; clip = null; cur = null; }
  if (!places) {
    const r = await get('files/places' + q({}));
    places = r.places; isAdmin = r.admin; account = r.user; home = places[0]?.path || '/';
  }
  const path = hashPath() || home, view = hashQuery();
  if (view.has('lixeira')) return trashPage();
  if (view.get('busca')) return searchPage(path, view.get('busca'), view.has('aqui'));
  if (path !== cur) { cur = path; picked.clear(); filter = ''; limit = 500; }
  let fail = '';
  const shared = isAdmin ? get('shares').then((r) => r.shares, () => []) : [], mapped = isAdmin ? networkUnits() : [];
  try {
    const r = await get('files' + q({ path }));
    entries = r.entries; writable = r.writable;
    const names = new Set(entries.map((e) => e.name)); for (const n of picked) if (!names.has(n)) picked.delete(n);
    if (reveal && parent(reveal) === path) {
      const n = reveal.slice(reveal.lastIndexOf('/') + 1); reveal = '';
      if (names.has(n)) { picked.add(n); hidden ||= n[0] === '.'; limit = Math.max(limit, entries.length); setTimeout(() => document.querySelector('.filelist .fr.on')?.scrollIntoView({ block: 'center' }), 100); }
    }
  } catch (e) { fail = e.message; entries = []; writable = false; }
  shares = await shared; units = await mapped;
  return page(fail);
}

function page(fail) {
  const list = h('div'), bar = h('div', { class: 'filebar card row' });
  const redraw = () => { bar.hidden = !!fail && !clip; drawBar(bar, redraw); drawList(list, redraw, fail); };
  const crumbs = [['/', '/']]; let acc = '';
  for (const p of cur.split('/').filter(Boolean)) { acc += '/' + p; crumbs.push([p, acc]); }
  const go = (here) => { location.hash = searchURL(cur, filter.trim(), here); };
  const more = h('div', { class: 'row searchmore' }, h('span', { class: 'muted' }, 'Não está aqui?'), cur !== '/' && btn('Buscar também nas subpastas', () => go(true), 'chip'), btn([icon('search'), 'Buscar em todas as pastas'], () => go(false), 'chip'));
  const search = h('input', { type: 'search', placeholder: 'Buscar', 'aria-label': 'Buscar nesta pasta; Enter busca em todas', value: filter, oninput: (e) => { filter = e.target.value; more.hidden = !filter.trim(); drawList(list, redraw, fail); }, onkeydown: (e) => { if (e.key === 'Enter' && filter.trim()) go(false); } });
  more.hidden = !filter.trim();
  const pickFiles = h('input', { type: 'file', multiple: true, hidden: true, onchange: (e) => { upload([...e.target.files].map((f) => [f, f.name])); e.target.value = ''; } });
  const pickDir = h('input', { type: 'file', webkitdirectory: true, hidden: true, onchange: (e) => { upload([...e.target.files].map((f) => [f, f.webkitRelativePath || f.name])); e.target.value = ''; } });
  redraw();
  const box = h('div', { class: 'stack filebox' },
    h('div', { class: 'row between' },
      h('div', { class: 'crumbs row', role: 'navigation', 'aria-label': 'Caminho' }, iconBtn('up', 'Pasta acima', () => open(parent(cur))), crumbs.map(([n, p], i) => h('button', { type: 'button', class: 'crumb', 'aria-current': i === crumbs.length - 1 ? 'location' : null, onclick: () => open(p) }, n))),
      h('div', { class: 'row tools' }, search, iconBtn(grid ? 'rows' : 'grid', grid ? 'Ver em lista' : 'Ver em grade', () => { grid = !grid; localStorage.setItem('painel-grade', grid ? '1' : '0'); refresh(); }))),
    more, bar, list);
  let depth = 0;
  const files = (e) => writable && [...e.dataTransfer.types].includes('Files');
  box.addEventListener('dragenter', (e) => { if (files(e)) { e.preventDefault(); depth++; box.classList.add('drop'); } });
  box.addEventListener('dragover', (e) => { if (files(e)) e.preventDefault(); });
  box.addEventListener('dragleave', (e) => { if (files(e) && --depth <= 0) { depth = 0; box.classList.remove('drop'); } });
  box.addEventListener('drop', async (e) => { if (!files(e)) return; e.preventDefault(); depth = 0; box.classList.remove('drop'); upload(await dropped(e.dataTransfer)); });

  // O menu do navegador só continua nos campos de texto, onde serve para colar.
  const zone = h('div', { class: 'files', oncontextmenu: (e) => { if (e.target.closest('input:not([type=checkbox])')) return; e.preventDefault(); if (!fail && box.contains(e.target)) menuAt(e, folderMenu(() => pickFiles.click(), () => pickDir.click(), redraw)); } });
  return [
    head('Arquivos', null, h('button', { type: 'button', class: 'btn', disabled: !writable, onclick: () => newItem() }, icon('plus'), 'Novo'), h('button', { type: 'button', class: 'btn', disabled: !writable, onclick: () => pickDir.click() }, 'Enviar pasta'), h('button', { type: 'button', class: 'btn main', disabled: !writable, onclick: () => pickFiles.click() }, icon('upload'), 'Enviar arquivos'), pickFiles, pickDir),
    adminNote(),
    (zone.append(sidebar(cur), box), zone)];
}
const adminNote = () => admin && h('p', { class: 'note warn files-admin' }, 'Modo administrador: você está agindo como root e pode alterar qualquer arquivo do servidor.');
function sidebar(now) {
  const toggle = check('Modo administrador', admin);
  toggle.input.addEventListener('change', () => { admin = toggle.input.checked; places = null; refresh(); });
  return h('aside', { class: 'places' }, places.map((p) => h('button', { type: 'button', 'aria-current': p.path === now ? 'page' : null, onclick: () => open(p.path), oncontextmenu: (e) => menuAt(e, placeMenu(p)) }, icon(p.icon), h('span', { class: 'cut' }, p.name))),
    h('button', { type: 'button', 'aria-current': now === '?lixeira' ? 'page' : null, onclick: () => { location.hash = '#arquivos/?lixeira'; } }, icon('trash'), h('span', { class: 'cut' }, 'Lixeira')),
    // As desligadas não estão em places: o servidor não as abre enquanto não voltam.
    units.filter((u) => !places.some((p) => p.path === u.dir)).map((u) => h('button', { type: 'button', class: 'off', title: u.error || 'Desconectada', onclick: () => networkDialog(netChanged) }, icon('net'), h('span', { class: 'cut' }, u.name), h('span', { class: 'small' }, 'desligada'))),
    isAdmin && h('button', { type: 'button', onclick: () => (units.length ? networkDialog(netChanged) : mapDrive(null, netChanged)) }, icon(units.length ? 'net' : 'plus'), h('span', { class: 'cut' }, units.length ? 'Unidades de rede' : 'Mapear unidade de rede')),
    isAdmin && h('button', { type: 'button', onclick: sharesDialog }, icon('share'), h('span', { class: 'cut' }, 'Compartilhadas')), isAdmin && h('div', { class: 'admin' }, toggle.el));
}

// ---- menu do botão direito ----
let closeMenu = null;
// items: [ícone, texto, ação, { danger, disabled }], ou null para uma divisória.
function menuAt(ev, items, row) {
  ev.preventDefault(); ev.stopPropagation(); closeMenu?.();
  const back = document.activeElement, r = ev.currentTarget.getBoundingClientRect(), byKey = !ev.clientX && !ev.clientY;
  const el = h('div', { class: 'menu', role: 'menu', tabindex: '-1' }, items.filter((it) => it !== false).filter((it, i, l) => it || (i && i < l.length - 1 && l[i - 1])).map((it) => (it ? h('button', { type: 'button', role: 'menuitem', tabindex: '-1', class: it[3]?.danger ? 'danger' : '', disabled: it[3]?.disabled, onclick: () => { close(); it[2](); } }, icon(it[0]), h('span', {}, it[1])) : h('hr'))));
  const ctl = new AbortController(), on = (t, k, f, o) => t.addEventListener(k, f, { signal: ctl.signal, ...o });
  const close = () => { if (closeMenu !== close) return; closeMenu = null; ctl.abort(); el.remove(); row?.classList.remove('on'); if (back?.isConnected) back.focus({ preventScroll: true }); };
  closeMenu = close; row?.classList.add('on');
  document.body.append(el);
  const x = byKey ? r.left + 20 : ev.clientX, y = byKey ? r.bottom : ev.clientY;
  el.style.left = Math.max(8, Math.min(x, innerWidth - el.offsetWidth - 8)) + 'px';
  el.style.top = Math.max(8, Math.min(y, innerHeight - el.offsetHeight - 8)) + 'px';
  on(document, 'pointerdown', (e) => { if (!el.contains(e.target)) close(); }, { capture: true });
  on(window, 'blur', close); on(window, 'resize', close); on(window, 'hashchange', close); on(document, 'scroll', (e) => { if (e.target !== el) close(); }, { capture: true });
  on(el, 'contextmenu', (e) => e.preventDefault());
  on(el, 'keydown', (e) => {
    const all = [...el.querySelectorAll('button:not(:disabled)')], i = all.indexOf(document.activeElement);
    const to = { ArrowDown: (i + 1) % all.length, ArrowUp: (i <= 0 ? all.length : i) - 1, Home: 0, End: all.length - 1 }[e.key];
    if (to !== undefined) { e.preventDefault(); all[to]?.focus(); } else if (e.key === 'Escape' || e.key === 'Tab') { e.preventDefault(); close(); }
  });
  el.focus({ preventScroll: true });
}
const shareOf = (path) => shares.find((s) => s.path === path);
const shareItem = (path) => isAdmin && path !== '/' && ['share', shareOf(path) ? 'Compartilhamento na rede' : 'Compartilhar na rede', () => shareDialog(path)];
function itemMenu(e, redraw) {
  const sel = picked.has(e.name) ? selected() : [e], paths = sel.map((x) => join(cur, x.name)), one = sel.length === 1, path = join(cur, e.name), dir = e.type === 'dir';
  const take = (move) => () => { clip = { paths, move, admin }; picked.clear(); redraw(); };
  return [
    one && [dir ? 'folder' : 'file', 'Abrir', () => openEntry(e)], ['download', one ? 'Baixar' : `Baixar ${count(sel.length)}`, () => download(paths)], null,
    ['copy', 'Copiar', take(false)], ['cut', 'Mover', take(true)], one && dir && !!clip && ['paste', clip.move ? 'Mover para esta pasta' : 'Colar nesta pasta', () => paste(path)],
    one && ['pencil', 'Renomear', () => rename(e)], one && isZip(e) && ['archive', 'Extrair aqui', () => unzip(path), { disabled: !writable }], null,
    one && dir && !e.link && shareItem(path), one && !e.link && ['info', 'Propriedades', () => props(path)], null,
    ['trash', 'Excluir', () => remove(sel), { danger: true }]];
}
function folderMenu(sendFiles, sendDir, redraw) {
  const ro = { disabled: !writable };
  return [['folder', 'Nova pasta', () => newItem('dir'), ro], ['file', 'Novo arquivo de texto', () => newItem('file'), ro], ['upload', 'Enviar arquivos', sendFiles, ro], ['upload', 'Enviar pasta', sendDir, ro], null,
    !!clip && ['paste', clip.move ? 'Mover para cá' : 'Colar', () => paste(), ro], ['rows', 'Selecionar tudo', () => { shown().forEach((e) => picked.add(e.name)); redraw(); }], ['restart', 'Atualizar', refresh], null,
    shareItem(cur), ['info', 'Propriedades desta pasta', () => props(cur)]];
}
const placeMenu = (p) => {
  const u = units.find((x) => x.dir === p.path);
  return [['folder', 'Abrir', () => open(p.path)], !u && shareItem(p.path), ['info', 'Propriedades', () => props(p.path)], null, u && ['gear', 'Configurar unidade de rede', () => mapDrive(u, netChanged)], u && ['trash', 'Desconectar', () => removeUnit(u, netChanged), { danger: true }]].filter((x) => x !== undefined);
};

const selected = () => entries.filter((e) => picked.has(e.name));
function drawBar(bar, redraw) {
  const sel = selected(), one = sel.length === 1 ? sel[0] : null, paths = sel.map((e) => join(cur, e.name));
  const b = (ic, label, fn, cls = '') => h('button', { type: 'button', class: 'btn flat ' + cls, onclick: fn }, icon(ic), h('span', {}, label));
  const clear = () => { picked.clear(); redraw(); };
  const show = check('Mostrar ocultos', hidden); show.input.addEventListener('change', () => { hidden = show.input.checked; redraw(); });
  bar.replaceChildren(...(sel.length ? [
    h('b', {}, count(sel.length)), b('download', 'Baixar', () => download(paths)),
    b('copy', 'Copiar', () => { clip = { paths, move: false, admin }; clear(); }), b('cut', 'Mover', () => { clip = { paths, move: true, admin }; clear(); }),
    one && b('pencil', 'Renomear', () => rename(one)), one && writable && isZip(one) && b('archive', 'Extrair aqui', () => unzip(join(cur, one.name))), one && !one.link && b('info', 'Propriedades', () => props(join(cur, one.name))),
    b('trash', 'Excluir', () => remove(sel), 'danger'), h('span', { class: 'grow' }), btn('Limpar seleção', clear, 'flat'),
  ] : clip ? [
    h('span', { class: 'grow' }, `${count(clip.paths.length)} para ${clip.move ? 'mover' : 'copiar'}. Abra a pasta de destino.`),
    btn(clip.move ? 'Mover para cá' : 'Copiar para cá', () => paste(), 'main', { disabled: !writable }), btn('Cancelar', () => { clip = null; redraw(); }),
  ] : [h('span', { class: 'muted grow' }, count(shown().length), !writable && ', somente leitura para o seu usuário'), show.el]).flat().filter(Boolean));
}

function shown() {
  const f = filter.toLowerCase(), cmp = { name: () => 0, size: (a, b) => a.size - b.size, mtime: (a, b) => a.mtime - b.mtime }[sort.by];
  return entries.filter((e) => (hidden || e.name[0] !== '.') && e.name.toLowerCase().includes(f))
    .sort((a, b) => (b.type === 'dir') - (a.type === 'dir') || (cmp(a, b) || a.name.localeCompare(b.name, 'pt-BR', { numeric: true })) * (sort.up ? 1 : -1));
}
function drawList(box, redraw, fail) {
  if (fail) { box.replaceChildren(h('div', { class: 'card empty' }, h('p', {}, fail[0].toUpperCase() + fail.slice(1)), h('div', { class: 'row' }, btn('Ir para a minha pasta', () => open(home)), btn('Tentar de novo', refresh)))); return; }
  const all = shown();
  if (!all.length) { box.replaceChildren(h('div', { class: 'card empty muted' }, filter ? 'Nada com esse nome nesta pasta.' : writable ? 'Pasta vazia. Arraste arquivos para cá ou use Enviar arquivos.' : 'Pasta vazia.')); return; }
  const pick = (e, on) => { if (on) picked.add(e.name); else picked.delete(e.name); redraw(); };
  const th = (by, label) => h('button', { type: 'button', class: 'th', onclick: () => { sort = { by, up: sort.by === by ? !sort.up : by === 'name' }; redraw(); } }, label, sort.by === by ? (sort.up ? ' ↑' : ' ↓') : '');
  const every = h('input', { type: 'checkbox', 'aria-label': 'Selecionar tudo', onchange: (e) => { all.forEach((x) => (e.target.checked ? picked.add(x.name) : picked.delete(x.name))); redraw(); } });
  every.checked = all.every((e) => picked.has(e.name)); every.indeterminate = !every.checked && all.some((e) => picked.has(e.name));
  box.replaceChildren(h('div', { class: 'card filelist' + (grid ? ' grid' : '') },
    h('div', { class: 'fr fh' }, every, h('span'), th('name', 'Nome'), th('size', 'Tamanho'), th('mtime', 'Modificado'), h('span', { class: 'fo' }, 'Dono'), h('span')),
    all.slice(0, limit).map((e) => {
      const [ic, color] = LOOK(kindOf(e)), c = h('input', { type: 'checkbox', 'aria-label': 'Selecionar ' + e.name, onchange: (ev) => pick(e, ev.target.checked) });
      c.checked = picked.has(e.name);
      const row = h('div', { oncontextmenu: (ev) => menuAt(ev, itemMenu(e, redraw), row), class: 'fr' + (c.checked ? ' on' : '') + (clip?.move && clip.paths.includes(join(cur, e.name)) ? ' cutting' : '') }, c, h('span', { class: 'fi', style: { color } }, icon(ic)),
        h('button', { type: 'button', class: 'fname cut', title: e.link ? `${e.name} → ${e.link}` : e.name, onclick: () => openEntry(e) }, e.name, e.link && h('span', { class: 'muted small' }, ' (atalho)'), shareOf(join(cur, e.name)) && h('span', { class: 'shared', title: shareOf(join(cur, e.name)).public ? 'Pasta pública na rede' : 'Compartilhada na rede' }, icon('share'))),
        h('span', { class: 'fs num' }, e.type === 'dir' ? '' : size(e.size)), h('span', { class: 'fm num' }, date(e.mtime)), h('span', { class: 'fo cut', title: `${e.owner}:${e.group} ${rwx(e.mode)}` }, e.owner), iconBtn('more', 'Opções de ' + e.name, (ev) => menuAt(ev, itemMenu(e, redraw), row), 'fmore'));
      return row;
    })), all.length > limit && h('div', { class: 'row morefiles' }, btn(`Mostrar mais (${all.length - limit} restantes)`, () => { limit += 1000; redraw(); })));
  [...box.childNodes].forEach((n) => n.nodeType === 3 && n.remove());
}

// ---- abrir ----
const ticket = async (paths) => (await post('files/ticket' + q({}), { paths })).url;
async function download(paths) {
  try { const a = h('a', { href: await ticket(paths), download: '' }); document.body.append(a); a.click(); a.remove(); } catch (e) { toast(e.message); }
}
async function openEntry(e) {
  const p = e.path || join(cur, e.name), k = kindOf(e);
  if (k === 'dir') return open(p);
  if (e.type !== 'file') return toast('Este item não é um arquivo comum.');
  try {
    if (['image', 'video', 'audio', 'pdf'].includes(k)) {
      const url = (await ticket([p])) + '?ver=1';
      const el = k === 'image' ? h('img', { src: url, alt: e.name }) : k === 'pdf' ? h('div', {}, h('a', { class: 'btn main', href: url, target: '_blank', rel: 'noopener' }, 'Abrir PDF em outra aba')) : h(k, { src: url, controls: true, autoplay: true });
      if (k !== 'pdf') el.addEventListener('error', () => el.replaceWith(h('p', { class: 'note' }, 'O navegador não consegue mostrar este formato. Baixe o arquivo para abrir.')));
      const d = modal({ title: e.name, wide: true, cancel: 'Fechar', body: h('div', { class: 'stack' }, h('div', { class: 'preview' }, el), h('div', {}, btn([icon('download'), 'Baixar'], () => download([p])))) });
      d.addEventListener('close', () => el.pause?.());
      return;
    }
    if (k === 'text' || e.size < 200e3) {
      let t; try { t = await get('files/text' + q({ path: p })); } catch (x) { if (k === 'text') throw x; }
      if (t) return edit(p, e, t);
    }
  } catch (x) { return toast(x.message); }
  modal({ title: e.name, cancel: 'Fechar', body: h('div', { class: 'stack' }, h('p', { class: 'muted' }, `${size(e.size)}, modificado em ${date(e.mtime)}`), h('p', {}, isZip(e) ? 'Extraia para ver o que há dentro.' : 'Este tipo de arquivo não abre no painel.'), h('div', { class: 'row' }, isZip(e) && btn([icon('archive'), 'Extrair aqui'], (ev) => { ev.target.closest('dialog').close(); unzip(p); }, 'main'), btn([icon('download'), 'Baixar'], () => download([p]), isZip(e) ? '' : 'main'))) });
}
function edit(p, e, t) {
  const crlf = t.text.includes('\r\n'); // a caixa de texto só devolve \n
  const y = h('textarea', { spellcheck: 'false', 'aria-label': e.name, readonly: !t.writable }); y.value = t.text;
  const start = y.value, as = admin;
  const d = modal({
    title: e.name, wide: true, cancel: 'Fechar', action: t.writable ? 'Salvar' : null, body: h('div', { class: 'stack' }, !t.writable && h('p', { class: 'note' }, 'Seu usuário pode ler este arquivo, mas não alterar.'), y, h('div', {}, btn([icon('download'), 'Baixar'], () => download([p])))),
    onsubmit: async () => { await put('files/content?' + new URLSearchParams({ path: p, mtime: t.mtime, ...(as && { admin: 1 }) }), new Blob([crlf ? y.value.replace(/\n/g, '\r\n') : y.value])).done; y.dataset.saved = '1'; toast('Arquivo salvo'); },
  });
  d.addEventListener('cancel', (ev) => { if (y.value !== start && !y.dataset.saved) { ev.preventDefault(); toast('Há alterações não salvas. Use Salvar ou Fechar.'); } });
}

// ---- alterar ----
function newItem(type = 'dir') {
  const kind = field('Tipo', { tag: 'select', value: type, options: [['dir', 'Pasta'], ['file', 'Arquivo de texto']] }), name = field('Nome', { required: true, maxlength: 255 });
  modal({ title: 'Novo', action: 'Criar', body: h('div', { class: 'stack' }, kind.el, name.el), onsubmit: async () => {
    const path = join(cur, okName(name.input.value));
    if (kind.input.value === 'dir') await post('files/mkdir' + q({}), { path }); else await put('files/content' + q({ path }), new Blob([])).done;
  } });
  name.input.focus();
}
function okName(n) { if (!n || n === '.' || n === '..' || n.includes('/')) throw new Error('nome inválido: não use barras'); return n; }
function rename(e) {
  const name = field('Novo nome', { required: true, maxlength: 255, value: e.name });
  modal({ title: 'Renomear', action: 'Renomear', body: name.el, onsubmit: async () => { await post('files/rename' + q({}), { path: join(cur, e.name), name: okName(name.input.value) }); picked.clear(); } });
  name.input.focus(); const dot = e.name.lastIndexOf('.'); name.input.setSelectionRange(0, dot > 0 && e.type !== 'dir' ? dot : e.name.length);
}
async function props(path) {
  const as = q({ path }); let e;
  try { e = await get('files/entry' + as); } catch (x) { return toast(x.message); }
  const line = (k, ...v) => h('div', { class: 'item' }, h('span', { class: 'muted' }, k), h('div', { class: 'wrap row' }, v));
  const dir = e.type === 'dir', exact = (n) => `${size(n)} (${n.toLocaleString('pt-BR')} bytes)`, total = h('span', {}, dir ? 'Calculando…' : exact(e.size)), inside = h('span', {}, 'Calculando…'), disk = h('span', {}, 'Calculando…');
  const boxes = [], cell = (bit, label) => { const c = h('input', { type: 'checkbox', 'aria-label': label, disabled: !e.mine }); c.checked = !!(e.mode & bit); boxes.push([bit, c]); return h('td', {}, c); };
  const sh = shareOf(path);
  const d = modal({
    title: path === '/' ? 'Sistema' : e.name, action: e.mine ? 'Salvar permissões' : null, cancel: 'Fechar', body: h('div', { class: 'stack' },
      h('div', {}, line('Tipo', dir ? 'Pasta' : 'Arquivo'), line('Local', path === '/' ? '/' : parent(path)), line('Tamanho', total), dir && line('Conteúdo', inside), line('Espaço no disco', disk), line('Modificado', date(e.mtime)), line('Dono e grupo', `${e.owner}, ${e.group}`),
        dir && isAdmin && path !== '/' && line('Na rede', sh ? address(sh.name) : 'Não compartilhada', btn(sh ? 'Configurar' : 'Compartilhar', () => { d.close(); shareDialog(path); }, 'chip'))),
      h('table', { class: 'perm' }, h('tr', {}, ['Permissões', 'Ler', 'Escrever', dir ? 'Entrar' : 'Executar'].map((t) => h('th', {}, t))),
        [['Dono', 6], ['Grupo', 3], ['Outros', 0]].map(([t, s]) => h('tr', {}, h('td', {}, t), cell(4 << s, t + ': ler'), cell(2 << s, t + ': escrever'), cell(1 << s, t + ': ' + (dir ? 'entrar' : 'executar'))))),
      !e.mine && h('p', { class: 'small muted' }, `Só o dono ou um administrador pode mudar as permissões.${isAdmin ? ' Ligue o modo administrador para alterar.' : ''}`)),
    onsubmit: async () => { await post('files/chmod' + as, { path, mode: boxes.reduce((m, [bit, c]) => m | (c.checked ? bit : 0), 0) }); toast('Permissões salvas'); },
  });
  try {
    const u = await get('files/usage' + as), some = (n, a, b) => `${n.toLocaleString('pt-BR')} ${n === 1 ? a : b}`;
    if (dir) {
      total.textContent = (u.partial ? 'Mais de ' : '') + exact(u.bytes);
      inside.textContent = `${some(u.files, 'arquivo', 'arquivos')}, ${some(u.dirs, 'pasta', 'pastas')}` + (u.denied ? ` (sem permissão para ler ${some(u.denied, 'pasta', 'pastas')})` : '');
    }
    disk.textContent = `${size(u.free)} livres de ${size(u.total)}`;
  } catch (x) { for (const n of [dir && total, inside, disk]) if (n) n.textContent = x.message; }
}

// ---- compartilhar na rede ----
let server = location.hostname;
// O app.js ainda está carregando neste ponto, por isso a consulta fica para depois.
if (!/^[a-z0-9.-]+$/i.test(server) || server === 'localhost') setTimeout(() => getToken() && get('system').then((s) => { server = s.ips?.find((i) => !i.includes(':')) || s.hostname; }, () => {}));
const address = (name) => `\\\\${server}\\${name}`;
function copyBox(text, label = 'Endereço') {
  const i = h('input', { readonly: true, value: text, 'aria-label': label, onfocus: () => i.select() });
  // O painel costuma abrir por http, onde o navegador não oferece navigator.clipboard.
  return h('div', { class: 'row copybox' }, i, btn([icon('copy'), 'Copiar'], () => { i.focus(); i.select(); toast(document.execCommand('copy') ? label + ' copiado' : 'Use Ctrl+C para copiar'); }));
}
// O Windows 11 atual recusa pastas sem senha; o comando guarda nele a conta das
// pastas públicas, uma vez por computador.
const publicLogin = (r) => r.publicPassword && h('div', { class: 'stack' }, h('p', {}, `Abre direto em TVs, celulares e em muitos computadores. O Windows 11 atual bloqueia pastas sem senha: se ele recusar, tecle Windows + R nesse computador, cole o comando abaixo e tente de novo. Se ele pedir usuário e senha, use ${r.publicUser} e ${r.publicPassword}.`),
  copyBox(`cmdkey /add:${server} /user:${r.publicUser} /pass:${r.publicPassword}`, 'Comando'));
let choices = 0;
function choice(label, options, value) {
  const n = 'escolha' + ++choices, inputs = options.map(([v]) => { const i = h('input', { type: 'radio', name: n, value: v }); i.checked = v === value; return i; });
  return { value: () => inputs.find((i) => i.checked).value, set: (v) => inputs.forEach((i) => { i.checked = i.value === v; }),
    el: h('div', { class: 'choice', role: 'radiogroup', 'aria-label': label }, h('b', {}, label), h('div', {}, options.map(([, t, sub], i) => h('label', {}, inputs[i], h('span', {}, t, h('small', {}, sub)))))) };
}
async function shareDialog(path) {
  let o; try { o = await get('shares/options?' + new URLSearchParams({ path })); } catch (x) { return toast(x.message); }
  if (!o.installed) {
    modal({ title: 'Compartilhar na rede', action: 'Instalar', body: h('div', { class: 'stack' }, h('p', {}, 'Para abrir pastas deste servidor no Windows, ele precisa do Samba, o programa de compartilhamento do Linux.'), h('p', { class: 'muted' }, 'A instalação é feita uma vez só, usa a internet e leva cerca de um minuto. Nenhuma pasta fica visível até você escolher.')),
      onsubmit: async () => { follow(await post('shares/install'), 'Instalado. Agora escolha quem pode abrir a pasta.', (ok, d) => { if (ok && d.open) { d.close(); shareDialog(path); } }); } });
    return;
  }
  const s = o.share, name = field('Nome na rede', { required: true, maxlength: 40, value: s?.name || o.name });
  const who = choice('Quem pode abrir', [['private', 'Só quem eu escolher', 'Cada pessoa entra com usuário e senha.'], ['public', 'Pasta pública', 'Qualquer pessoa da rede, sem usuário e senha.']], s?.public ? 'public' : 'private');
  const mode = choice('O que podem fazer', [['ro', 'Somente leitura', 'Ver e copiar os arquivos, sem alterar nada.'], ['rw', 'Ver e alterar', 'Também criar, mudar e excluir arquivos.']], s && !s.write ? 'ro' : 'rw');
  const risk = h('p', { class: 'note warn' }, 'Qualquer pessoa da rede poderá alterar e excluir os arquivos desta pasta.');
  const syncs = [], rows = o.accounts.sort((a, b) => (b.name === account) - (a.name === account)).map((a) => {
    const c = check(a.name, s ? s.users.includes(a.name) : a.name === account), hint = h('p', { class: 'small muted' });
    const pw = field(a.password ? 'Nova senha de rede (deixe vazio para manter a atual)' : 'Criar senha de rede', { type: 'password', autocomplete: 'new-password', minlength: 5, maxlength: 127 });
    const sync = () => {
      const on = c.input.checked && who.value() === 'private';
      pw.el.hidden = !on; pw.input.disabled = !on; pw.input.required = on && !a.password;
      hint.textContent = !on ? '' : a.access === 'none' ? 'Pelas permissões do Linux, esta conta não consegue abrir esta pasta.' : a.access === 'read' && mode.value() === 'rw' ? 'Pelas permissões do Linux, esta conta só consegue ver os arquivos.' : '';
      hint.hidden = !hint.textContent;
    };
    c.input.addEventListener('change', sync); syncs.push(sync);
    return { a, c, pw, el: h('div', { class: 'who stack' }, c.el, hint, pw.el) };
  });
  const people = h('div', { class: 'stack' }, h('div', { class: 'stack', role: 'group', 'aria-label': 'Usuários' }, h('b', {}, 'Usuários'), rows.map((r) => r.el), !rows.length && h('p', { class: 'note warn' }, 'Não há usuários comuns neste servidor. Crie um no terminal com: sudo adduser NOME')),
    h('p', { class: 'small muted' }, 'A senha de rede é a que o Windows vai pedir. Pode ser igual à do Linux, mas são separadas: mudar uma não muda a outra.'));
  const login = s?.public && publicLogin(o);
  const draw = () => { const pub = who.value() === 'public'; people.hidden = pub; risk.hidden = !pub || mode.value() !== 'rw'; if (login) login.hidden = !pub; syncs.forEach((f) => f()); };
  // Uma pasta aberta a todos começa como somente leitura; quem quiser muda.
  who.el.addEventListener('change', () => { if (who.value() === 'public' && !s?.public) mode.set('ro'); draw(); }); mode.el.addEventListener('change', draw); draw();
  const d = modal({
    title: s ? 'Compartilhamento de ' + s.name : 'Compartilhar na rede', action: s ? 'Salvar' : 'Compartilhar', body: h('div', { class: 'stack' }, h('p', { class: 'small muted wrap' }, o.path), s && copyBox(address(s.name)), name.el, who.el, mode.el, risk, people, login,
      s && h('div', {}, btn('Parar de compartilhar', () => { d.close(); stopShare(s); }, 'danger'))),
    onsubmit: async () => {
      const pub = who.value() === 'public', on = pub ? [] : rows.filter((r) => r.c.input.checked);
      if (!pub && !on.length) throw new Error('Escolha pelo menos um usuário.');
      const r = await post('shares', { path: o.path, name: name.input.value.trim(), write: mode.value() === 'rw', public: pub, users: on.map((x) => x.a.name), passwords: Object.fromEntries(on.filter((x) => x.pw.input.value).map((x) => [x.a.name, x.pw.input.value])) });
      if (s && (s.public || !pub)) toast('Compartilhamento salvo'); else shareReady(r, pub ? null : on.map((x) => x.a.name));
      if (s && r.firewall) toast('O firewall do servidor pode estar bloqueando o acesso. Libere com: sudo ufw allow Samba');
    },
  });
}
function shareReady(r, users) {
  modal({ title: 'Pasta compartilhada', cancel: 'Fechar', body: h('div', { class: 'stack' }, copyBox(address(r.name)),
    h('p', {}, 'No Windows, abra o Explorador de Arquivos, cole este endereço na barra de cima e tecle Enter.'),
    users ? h('p', {}, `Quando ele pedir, entre com o usuário ${users.join(' ou ')} e a senha de rede. Marque “Lembrar minhas credenciais” para não digitar de novo.`) : publicLogin(r),
    users && h('p', { class: 'small muted' }, 'Se o Windows recusar sem pedir a senha, clique com o botão direito em Este Computador, escolha Mapear unidade de rede e marque “Conectar usando credenciais diferentes”.'),
    h('p', { class: 'small muted wrap' }, `No Mac ou no Linux, use smb://${server}/${encodeURIComponent(r.name)}`),
    r.firewall && h('p', { class: 'note warn' }, 'O firewall deste servidor está ligado e pode bloquear o acesso. No terminal, libere com: sudo ufw allow Samba')) });
}
const stopShare = (s) => confirmar(`Parar de compartilhar ${s.name}?`, 'A pasta deixa de aparecer na rede. Os arquivos continuam no servidor.', 'Parar de compartilhar', async () => { await api('DELETE', 'shares/' + encodeURIComponent(s.name)); toast('A pasta não está mais na rede'); });
async function sharesDialog() {
  let r; try { r = await get('shares'); } catch (x) { return toast(x.message); }
  const d = modal({ title: 'Pastas compartilhadas', cancel: 'Fechar', wide: true, body: r.shares.length ? h('div', {}, r.shares.map((s) => h('div', { class: 'item' },
    h('div', {}, h('b', {}, address(s.name)), h('div', { class: 'facts' }, h('span', { class: 'wrap' }, s.path), h('span', {}, s.write ? 'ver e alterar' : 'somente leitura'), h('span', {}, s.public ? 'pasta pública' : s.users.join(', '))), s.missing && h('p', { class: 'small' }, 'A pasta não foi encontrada: ela mudou de lugar ou o disco não está montado.')),
    h('div', { class: 'row' }, !s.missing && btn('Configurar', () => { d.close(); shareDialog(s.path); }), btn('Parar', () => { d.close(); stopShare(s); }, 'danger')))))
    : h('p', { class: 'muted' }, 'Nenhuma pasta compartilhada. Clique com o botão direito em uma pasta e escolha Compartilhar na rede.') });
}
function remove(sel) {
  const what = sel.length === 1 ? sel[0].name : count(sel.length), forever = check('Excluir de vez, sem passar pela lixeira', false);
  const text = h('p', {}), draw = () => { text.textContent = forever.input.checked ? 'O espaço no disco é liberado na hora, e não dá para voltar atrás.' : `${sel.length === 1 ? 'O item vai' : 'Os itens vão'} para a lixeira, de onde você pode restaurar.`; };
  forever.input.addEventListener('change', draw); draw();
  modal({ title: `Excluir ${what}?`, action: 'Excluir', danger: true, body: h('div', { class: 'stack' }, text, forever.el), onsubmit: async () => {
    const f = forever.input.checked;
    quiet(await post('files/delete' + q({}), { paths: sel.map((e) => join(cur, e.name)), forever: f }), f ? 'Excluído de vez' : 'Enviado para a lixeira'); picked.clear();
  } });
}
const isZip = (e) => e.type === 'file' && /\.zip$/i.test(e.name);
async function unzip(path) {
  try { quiet(await post('files/unzip' + q({}), { path }), 'ZIP extraído na mesma pasta'); } catch (x) { toast(x.message); }
}
// Espera um pouco antes de abrir a janela de progresso, que só atrapalha nas
// tarefas rápidas.
async function quiet(j, ok) {
  try {
    for (let i = 0; i < 6; i++) {
      await new Promise((r) => setTimeout(r, i ? 300 : 80));
      const s = await get('jobs/' + j.job);
      if (s.state === 'ok') { toast(ok); return refresh(); }
      if (s.state === 'error') { toast(s.error); return refresh(); }
    }
  } catch { /* a janela de progresso mostra o erro */ }
  follow(j, ok + '.');
}
async function paste(dest = cur) {
  if (clip.admin !== admin) return toast(clip.admin ? 'Estes itens foram escolhidos no modo administrador. Ligue o modo ou escolha de novo.' : 'Estes itens foram escolhidos fora do modo administrador. Desligue o modo ou escolha de novo.');
  const c = clip, url = 'files/transfer' + q({});
  const send = async (conflict) => { const r = await post(url, { paths: c.paths, path: dest, move: c.move, conflict }); if (r.conflicts) return r.conflicts; clip = null; quiet(r, c.move ? 'Movido' : 'Copiado'); return null; };
  try { const names = await send(''); if (names) ask(names, async (how) => { await send(how); }); } catch (e) { toast(e.message); }
}
function ask(names, fn, skip) {
  const s = field('O que fazer?', { tag: 'select', options: [['rename', 'Manter os dois (o novo ganha um número)'], ['replace', 'Substituir (pastas são unidas)'], ...(skip ? [['skip', 'Pular os que já existem']] : [])] });
  modal({ title: names.length === 1 ? 'Já existe um item com esse nome' : `${names.length} itens já existem aqui`, action: 'Continuar', body: h('div', { class: 'stack' }, h('p', { class: 'wrap' }, names.slice(0, 8).join(', ') + (names.length > 8 ? ` e mais ${names.length - 8}` : '')), s.el), onsubmit: () => fn(s.input.value) });
}

// ---- lixeira ----
const trashed = new Set();
async function trashPage() {
  cur = null;
  let r, fail = ''; try { r = await get('files/trash' + q({})); } catch (e) { r = { items: [], bytes: 0 }; fail = e.message; }
  const items = r.items.sort((a, b) => b.at - a.at || a.name.localeCompare(b.name, 'pt-BR')), have = new Set(items.map((e) => e.file));
  for (const p of trashed) if (!have.has(p)) trashed.delete(p);
  const box = h('div', { class: 'stack filebox' }), sel = () => items.filter((e) => trashed.has(e.file));
  const run = async (url, body, ok) => { try { quiet(await post('files/trash/' + url + q({}), body), ok); trashed.clear(); } catch (x) { toast(x.message); } };
  const back = (l) => run('restore', { paths: l.map((e) => e.file) }, 'Restaurado');
  const purge = (l) => confirmar(`Excluir ${l.length === 1 ? l[0].name : count(l.length)} de vez?`, 'Não dá para voltar atrás.', 'Excluir de vez', () => run('purge', { paths: l.map((e) => e.file) }, 'Excluído de vez'));
  const empty = () => confirmar('Esvaziar a lixeira?', `${items.length === 1 ? 'O item que está nela será excluído' : `Os ${items.length} itens que estão nela serão excluídos`} de vez. Não dá para voltar atrás.`, 'Esvaziar', () => run('purge', { all: true }, 'Lixeira vazia'));
  const menu = (e) => { const l = trashed.has(e.file) ? sel() : [e]; return [['restart', l.length > 1 ? `Restaurar ${count(l.length)}` : 'Restaurar', () => back(l), { disabled: l.some((x) => !x.path) }], null, ['trash', 'Excluir de vez', () => purge(l), { danger: true }]]; };
  const draw = () => {
    if (!items.length) { box.replaceChildren(h('div', { class: 'card empty muted' }, fail || 'A lixeira está vazia.')); return; }
    const s = sel(), pick = (e, on) => { if (on) trashed.add(e.file); else trashed.delete(e.file); draw(); };
    const every = h('input', { type: 'checkbox', 'aria-label': 'Selecionar tudo', onchange: (e) => { items.forEach((x) => (e.target.checked ? trashed.add(x.file) : trashed.delete(x.file))); draw(); } });
    every.checked = s.length === items.length; every.indeterminate = s.length > 0 && !every.checked;
    box.replaceChildren(h('div', { class: 'filebar card row' }, s.length ? [h('b', {}, count(s.length)), btn([icon('restart'), 'Restaurar'], () => back(s), 'flat'), btn([icon('trash'), 'Excluir de vez'], () => purge(s), 'flat danger'), h('span', { class: 'grow' }), btn('Limpar seleção', () => { trashed.clear(); draw(); }, 'flat')]
      : h('span', { class: 'muted' }, `${count(items.length)}, ocupando ${r.partial ? 'mais de ' : ''}${size(r.bytes)}. O espaço só é liberado quando você exclui de vez.`)),
    h('div', { class: 'card filelist trashlist' }, h('div', { class: 'fr fh' }, every, h('span'), h('span', {}, 'Nome e lugar de origem'), h('span', { class: 'fs' }, 'Tamanho'), h('span', { class: 'fm' }, 'Excluído em'), h('span')),
      items.map((e) => {
        const c = h('input', { type: 'checkbox', 'aria-label': 'Selecionar ' + e.name, onchange: (ev) => pick(e, ev.target.checked) }); c.checked = trashed.has(e.file);
        const row = h('div', { class: 'fr' + (c.checked ? ' on' : ''), oncontextmenu: (ev) => menuAt(ev, menu(e), row) }, c, look(e),
          h('button', { type: 'button', class: 'fname', title: e.path, onclick: () => pick(e, !trashed.has(e.file)) }, h('span', { class: 'cut' }, e.name), h('span', { class: 'cut small muted' }, e.path ? parent(e.path) : 'origem desconhecida')),
          h('span', { class: 'fs num' }, size(e.size)), h('span', { class: 'fm num' }, e.at ? date(e.at) : ''), iconBtn('more', 'Opções de ' + e.name, (ev) => menuAt(ev, menu(e), row), 'fmore'));
        return row;
      })));
  };
  draw();
  return [head('Lixeira', admin ? 'Itens excluídos no modo administrador' : 'Só você vê os itens que excluiu', btn('Esvaziar lixeira', empty, 'danger', { disabled: !items.length })), adminNote(),
    h('div', { class: 'files' }, sidebar('?lixeira'), box)];
}
const look = (e) => { const [ic, color] = LOOK(kindOf(e)); return h('span', { class: 'fi', style: { color } }, icon(ic)); };

// ---- busca ----
let hunt = null; // a última busca fica guardada para o botão Voltar do navegador
addEventListener('hashchange', () => { if (hunt && !hunt.done && location.hash !== hunt.hash) hunt.stop(); });
function startHunt(key, path, text, here) {
  const ctl = new AbortController(), s = { key, hash: location.hash, items: [], seen: 0, denied: 0, done: false, stopped: false, error: '', draw: () => {} };
  s.stop = () => { s.stopped = s.done = true; ctl.abort(); s.draw(); };
  (async () => {
    try {
      const r = await fetch('/api/files/search' + q({ q: text, ...(here && { path }), ...(hidden && { hidden: 1 }) }), { headers: { Authorization: 'Bearer ' + getToken() }, signal: ctl.signal });
      if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || 'erro ' + r.status);
      const rd = r.body.pipeThrough(new TextDecoderStream()).getReader(); let rest = '';
      for (;;) {
        const { value, done } = await rd.read(); if (done) break;
        const lines = (rest + value).split('\n'); rest = lines.pop(); let fresh = false;
        for (const l of lines) { const v = JSON.parse(l); if (v.path) { s.items.push(v); fresh = true; } else Object.assign(s, v); }
        s.draw(fresh);
      }
      if (!s.done) throw new Error('a busca foi interrompida');
    } catch (e) { if (!s.stopped) s.error = e.message; }
    s.done = true; s.draw(true);
  })();
  return s;
}
function searchPage(path, text, here) {
  cur = null;
  const key = JSON.stringify([getToken(), admin, hidden, path, text, here]);
  if (hunt?.key !== key) { if (hunt && !hunt.done) hunt.stop(); hunt = startHunt(key, path, text, here); }
  const s = hunt, input = h('input', { type: 'search', value: text, 'aria-label': 'O que procurar', required: true }), status = h('p', { class: 'muted grow', role: 'status' }), list = h('div');
  const go = (h2) => { const t = input.value.trim(); if (!t) return; const to = searchURL(path, t, h2); if (to === location.hash) { hunt.stop(); hunt = null; refresh(); } else location.hash = to; };
  const stop = btn('Parar', () => s.stop(), 'chip'), again = btn('Buscar de novo', () => { hunt = null; refresh(); }, 'chip');
  const show = check('Incluir ocultos', hidden); show.input.addEventListener('change', () => { hidden = show.input.checked; refresh(); });
  const n = (v) => v.toLocaleString('pt-BR'), menu = (e) => [[e.type === 'dir' ? 'folder' : 'file', 'Abrir', () => openEntry(e)], ['folder', 'Mostrar na pasta', () => { reveal = e.path; open(parent(e.path)); }], ['download', 'Baixar', () => download([e.path])], !e.link && ['info', 'Propriedades', () => props(e.path)]];
  s.draw = (fresh = true) => {
    const got = s.items.length === 1 ? '1 resultado' : `${n(s.items.length)} resultados`;
    status.textContent = !s.done ? `Procurando… ${got} em ${n(s.seen)} itens` : s.error ? 'Não deu certo: ' + s.error : s.stopped ? `Busca interrompida, com ${got}.` : (s.more ? `Mostrando os primeiros ${n(s.items.length)}. Digite mais palavras para achar o que falta.` : `${got}.`) + (s.denied ? ` ${s.denied === 1 ? '1 pasta ficou' : n(s.denied) + ' pastas ficaram'} de fora: seu usuário não pode abrir.` : '');
    stop.hidden = s.done; again.hidden = !s.done;
    if (!fresh) return;
    for (const e of s.items.slice(list.firstChild?.childElementCount || 0)) {
      if (!list.firstChild) list.append(h('div', { class: 'card filelist foundlist' }));
      const row = h('div', { class: 'fr', oncontextmenu: (ev) => menuAt(ev, menu(e), row) }, look(e), h('button', { type: 'button', class: 'fname', title: e.path, onclick: () => openEntry(e) }, h('span', { class: 'cut' }, e.name), h('span', { class: 'cut small muted' }, parent(e.path))),
        h('span', { class: 'fs num' }, e.type === 'dir' ? '' : size(e.size)), h('span', { class: 'fm num' }, date(e.mtime)), iconBtn('more', 'Opções de ' + e.name, (ev) => menuAt(ev, menu(e), row), 'fmore'));
      list.firstChild.append(row);
    }
    if (s.done && !s.items.length && !s.error) list.replaceChildren(h('div', { class: 'card empty muted' }, 'Nenhum arquivo ou pasta com esse nome.'));
  };
  s.draw();
  const scope = (label, h2) => { const b = btn(label, () => go(h2), 'chip'); b.setAttribute('aria-pressed', String(here === h2)); return b; };
  return [head('Buscar arquivos'), adminNote(), h('div', { class: 'files' }, sidebar(null), h('div', { class: 'stack filebox' },
    h('form', { class: 'row searchform', onsubmit: (e) => { e.preventDefault(); go(here); } }, iconBtn('up', 'Voltar para a pasta', () => open(path)), h('div', { class: 'grow' }, input), h('button', { class: 'btn main' }, icon('search'), 'Buscar')),
    h('div', { class: 'row' }, scope('Todas as pastas', false), path !== '/' && scope(`Só em ${path.split('/').pop()}`, true), h('span', { class: 'grow' }), show.el),
    h('div', { class: 'row' }, status, stop, again), list))];
}

// ---- enviar ----
function put(url, blob, onprogress) {
  const x = new XMLHttpRequest();
  const done = new Promise((ok, no) => {
    x.open('PUT', '/api/' + url); x.setRequestHeader('Authorization', 'Bearer ' + getToken()); x.setRequestHeader('Content-Type', 'application/octet-stream');
    if (onprogress) x.upload.onprogress = (e) => onprogress(e.loaded);
    x.onload = () => { let v = {}; try { v = JSON.parse(x.responseText); } catch { /* resposta sem corpo */ } if (x.status === 200) ok(v); else no(new Error(v.error || 'erro ' + x.status)); };
    x.onerror = () => no(new Error('o envio foi interrompido')); x.onabort = () => no(new Error('cancelado'));
    x.send(blob);
  });
  return { done, abort: () => x.abort() };
}
async function dropped(dt) {
  const plain = [...dt.files], roots = [...dt.items].map((i) => i.webkitGetAsEntry?.()).filter(Boolean), out = [];
  if (!roots.length) return plain.map((f) => [f, f.name]);
  const walk = async (e) => {
    if (e.isFile) { const f = await new Promise((ok, no) => e.file(ok, no)); out.push([f, e.fullPath.slice(1)]); return; }
    const r = e.createReader();
    for (;;) { const l = await new Promise((ok, no) => r.readEntries(ok, no)); if (!l.length) break; for (const x of l) await walk(x); }
  };
  try { for (const e of roots) await walk(e); } catch { toast('Não consegui ler alguns dos itens arrastados.'); }
  return out;
}
const queue = []; let sending = false, tray = null;
addEventListener('beforeunload', (e) => { if (sending) e.preventDefault(); });
function upload(list) {
  if (!list.length) return;
  const have = new Set(entries.map((e) => e.name)), top = (r) => r.split('/')[0], clash = [...new Set(list.map(([, r]) => top(r)).filter((n) => have.has(n)))];
  const dest = cur, as = admin, add = (how) => {
    const seen = new Map(); // pastas repetidas recebem um nome novo, igual para todos os arquivos
    for (const [f, rel] of list) {
      let name = rel;
      if (have.has(top(rel))) {
        if (how === 'skip') continue;
        if (how === 'rename' && rel.includes('/')) {
          const t = top(rel); if (!seen.has(t)) { let i = 2; while (have.has(`${t} (${i})`)) i++; seen.set(t, `${t} (${i})`); }
          name = seen.get(t) + rel.slice(t.length);
        }
      }
      queue.push({ f, name, url: 'files/content?' + new URLSearchParams({ path: join(dest, name), conflict: how === 'skip' ? '' : how, ...(name.includes('/') && { parents: 1 }), ...(as && { admin: 1 }) }) });
    }
    send();
  };
  if (clash.length) ask(clash, async (how) => add(how), true); else add('');
}
async function send() {
  if (sending || !queue.length) return;
  sending = true; let ok = 0, sent = 0, stop = false, now = null; const failed = [];
  const text = h('div', { class: 'cut' }), bar = h('div');
  tray?.remove();
  tray = h('div', { class: 'tray card stack', role: 'status' }, text, bar, h('div', { class: 'row' }, btn('Cancelar envio', () => { stop = true; queue.length = 0; now?.abort(); })));
  document.body.append(tray);
  while (queue.length && !stop) {
    const it = queue.shift(), total = sent + it.f.size + queue.reduce((n, x) => n + x.f.size, 0);
    const show = (n) => { text.textContent = `Enviando ${it.name}` + (queue.length ? ` (faltam ${queue.length})` : ''); bar.replaceChildren(meter(total ? ((sent + n) / total) * 100 : 0, 'Progresso do envio')); };
    show(0); now = put(it.url, it.f, show);
    try { await now.done; ok++; } catch (e) { if (!stop) failed.push(`${it.name}: ${e.message}`); }
    sent += it.f.size;
  }
  sending = false; tray.remove(); tray = null;
  if (location.hash.startsWith('#arquivos')) refresh();
  if (failed.length) modal({ title: `${failed.length === 1 ? '1 arquivo não foi enviado' : failed.length + ' arquivos não foram enviados'}`, cancel: 'Fechar', body: h('pre', {}, failed.join('\n')) });
  else toast(stop ? 'Envio cancelado' : ok === 1 ? 'Arquivo enviado' : `${ok} arquivos enviados`);
}
