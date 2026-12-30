// Gerenciador de arquivos. O servidor age com o usuário do Linux que está
// logado, então a tela só mostra os erros de permissão que ele devolver.
import { h, icon, btn, iconBtn, size, meter, toast, api, get, post, modal, confirmar, field, check, follow, head, refresh, getToken } from './app.js';

const KINDS = {
  image: ['image', '#0a7cc4', 'png jpg jpeg gif webp avif bmp ico svg'], video: ['film', '#d6456b', 'mp4 m4v webm ogv mov mkv'], audio: ['music', '#7c4dbe', 'mp3 ogg oga opus wav flac m4a aac'],
  pdf: ['file', '#c9553d', 'pdf'], zip: ['archive', '#b0772a', 'zip tar gz tgz bz2 xz zst 7z rar deb iso img'],
  text: ['file', '#56696c', 'txt md log csv tsv json yml yaml xml html htm css js ts py sh bash conf cfg ini env toml go c h cpp java php rb sql service rules list srt'],
};
const KIND = new Map(Object.entries(KINDS).flatMap(([k, v]) => v[2].split(' ').map((e) => [e, k])));
const kindOf = (e) => (e.type === 'dir' ? 'dir' : e.type !== 'file' ? 'other' : KIND.get(e.name.toLowerCase().split('.').pop()) || 'other');
const LOOK = (k) => (k === 'dir' ? ['folder', '#0f6f6a'] : KINDS[k] || ['file', '#56696c']);

let places = null, home = '/', isAdmin = false, admin = false, who = null;
let cur = null, writable = false, entries = [], filter = '', limit = 500;
let sort = { by: 'name', up: true }, grid = localStorage.getItem('painel-grade') === '1', hidden = false;
let clip = null; // { paths, move, admin }
const picked = new Set();

const join = (dir, name) => (dir === '/' ? '/' : dir + '/') + name;
const parent = (p) => p.slice(0, p.lastIndexOf('/')) || '/';
const q = (o) => '?' + new URLSearchParams({ ...o, ...(admin && { admin: 1 }) });
const open = (p) => { const to = '#arquivos' + p.split('/').map(encodeURIComponent).join('/'); if (location.hash === to) refresh(); else location.hash = to; };
const date = (ms) => new Date(ms).toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', year: 'numeric', hour: '2-digit', minute: '2-digit' });
const count = (n) => (n === 1 ? '1 item' : `${n} itens`);
const rwx = (m) => [6, 3, 0].map((s) => ((m >> s) & 4 ? 'r' : '-') + ((m >> s) & 2 ? 'w' : '-') + ((m >> s) & 1 ? 'x' : '-')).join('');

function hashPath() {
  const i = location.hash.indexOf('/');
  try { return i < 0 ? '' : decodeURIComponent(location.hash.slice(i)); } catch { return ''; }
}

export async function filesPage() {
  // Outra pessoa pode ter entrado sem recarregar a página.
  if (who !== getToken()) { who = getToken(); places = null; admin = false; clip = null; cur = null; }
  if (!places) {
    const r = await get('files/places' + q({}));
    places = r.places; isAdmin = r.admin; home = places[0]?.path || '/';
  }
  const path = hashPath() || home;
  if (path !== cur) { cur = path; picked.clear(); filter = ''; limit = 500; }
  let fail = '';
  try {
    const r = await get('files' + q({ path }));
    entries = r.entries; writable = r.writable;
    const names = new Set(entries.map((e) => e.name)); for (const n of picked) if (!names.has(n)) picked.delete(n);
  } catch (e) { fail = e.message; entries = []; writable = false; }
  return page(fail);
}

function page(fail) {
  const list = h('div'), bar = h('div', { class: 'filebar card row' });
  const redraw = () => { bar.hidden = !!fail && !clip; drawBar(bar, redraw); drawList(list, redraw, fail); };
  const crumbs = [['/', '/']]; let acc = '';
  for (const p of cur.split('/').filter(Boolean)) { acc += '/' + p; crumbs.push([p, acc]); }
  const search = h('input', { type: 'search', placeholder: 'Filtrar nesta pasta', 'aria-label': 'Filtrar nesta pasta', value: filter, oninput: (e) => { filter = e.target.value; drawList(list, redraw, fail); } });
  const pickFiles = h('input', { type: 'file', multiple: true, hidden: true, onchange: (e) => { upload([...e.target.files].map((f) => [f, f.name])); e.target.value = ''; } });
  const pickDir = h('input', { type: 'file', webkitdirectory: true, hidden: true, onchange: (e) => { upload([...e.target.files].map((f) => [f, f.webkitRelativePath || f.name])); e.target.value = ''; } });
  redraw();
  const box = h('div', { class: 'stack filebox' },
    h('div', { class: 'row between' },
      h('div', { class: 'crumbs row', role: 'navigation', 'aria-label': 'Caminho' }, iconBtn('up', 'Pasta acima', () => open(parent(cur))), crumbs.map(([n, p], i) => h('button', { type: 'button', class: 'crumb', 'aria-current': i === crumbs.length - 1 ? 'location' : null, onclick: () => open(p) }, n))),
      h('div', { class: 'row tools' }, search, iconBtn(grid ? 'rows' : 'grid', grid ? 'Ver em lista' : 'Ver em grade', () => { grid = !grid; localStorage.setItem('painel-grade', grid ? '1' : '0'); refresh(); }))),
    bar, list);
  let depth = 0;
  const files = (e) => writable && [...e.dataTransfer.types].includes('Files');
  box.addEventListener('dragenter', (e) => { if (files(e)) { e.preventDefault(); depth++; box.classList.add('drop'); } });
  box.addEventListener('dragover', (e) => { if (files(e)) e.preventDefault(); });
  box.addEventListener('dragleave', (e) => { if (files(e) && --depth <= 0) { depth = 0; box.classList.remove('drop'); } });
  box.addEventListener('drop', async (e) => { if (!files(e)) return; e.preventDefault(); depth = 0; box.classList.remove('drop'); upload(await dropped(e.dataTransfer)); });

  const toggle = check('Modo administrador', admin);
  toggle.input.addEventListener('change', () => { admin = toggle.input.checked; places = null; refresh(); });
  return [
    head('Arquivos', null, h('button', { type: 'button', class: 'btn', disabled: !writable, onclick: newItem }, icon('plus'), 'Novo'), h('button', { type: 'button', class: 'btn', disabled: !writable, onclick: () => pickDir.click() }, 'Enviar pasta'), h('button', { type: 'button', class: 'btn main', disabled: !writable, onclick: () => pickFiles.click() }, icon('upload'), 'Enviar arquivos'), pickFiles, pickDir),
    admin && h('p', { class: 'note warn files-admin' }, 'Modo administrador: você está agindo como root e pode alterar qualquer arquivo do servidor.'),
    h('div', { class: 'files' },
      h('aside', { class: 'places' }, places.map((p) => h('button', { type: 'button', 'aria-current': p.path === cur ? 'page' : null, onclick: () => open(p.path) }, icon(p.icon), h('span', { class: 'cut' }, p.name))), isAdmin && h('div', { class: 'admin' }, toggle.el)),
      box)];
}

const selected = () => entries.filter((e) => picked.has(e.name));
function drawBar(bar, redraw) {
  const sel = selected(), one = sel.length === 1 ? sel[0] : null, paths = sel.map((e) => join(cur, e.name));
  const b = (ic, label, fn, cls = '') => h('button', { type: 'button', class: 'btn flat ' + cls, onclick: fn }, icon(ic), h('span', {}, label));
  const clear = () => { picked.clear(); redraw(); };
  const show = check('Mostrar ocultos', hidden); show.input.addEventListener('change', () => { hidden = show.input.checked; redraw(); });
  bar.replaceChildren(...(sel.length ? [
    h('b', {}, count(sel.length)), b('download', 'Baixar', () => download(paths)),
    b('copy', 'Copiar', () => { clip = { paths, move: false, admin }; clear(); }), b('cut', 'Mover', () => { clip = { paths, move: true, admin }; clear(); }),
    one && b('pencil', 'Renomear', () => rename(one)), one && !one.link && b('info', 'Propriedades', () => props(one)),
    b('trash', 'Excluir', () => remove(sel), 'danger'), h('span', { class: 'grow' }), btn('Limpar seleção', clear, 'flat'),
  ] : clip ? [
    h('span', { class: 'grow' }, `${count(clip.paths.length)} para ${clip.move ? 'mover' : 'copiar'}. Abra a pasta de destino.`),
    btn(clip.move ? 'Mover para cá' : 'Copiar para cá', paste, 'main', { disabled: !writable }), btn('Cancelar', () => { clip = null; redraw(); }),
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
    h('div', { class: 'fr fh' }, every, h('span'), th('name', 'Nome'), th('size', 'Tamanho'), th('mtime', 'Modificado'), h('span', { class: 'fo' }, 'Dono')),
    all.slice(0, limit).map((e) => {
      const [ic, color] = LOOK(kindOf(e)), c = h('input', { type: 'checkbox', 'aria-label': 'Selecionar ' + e.name, onchange: (ev) => pick(e, ev.target.checked) });
      c.checked = picked.has(e.name);
      return h('div', { class: 'fr' + (c.checked ? ' on' : '') + (clip?.move && clip.paths.includes(join(cur, e.name)) ? ' cutting' : '') }, c, h('span', { class: 'fi', style: { color } }, icon(ic)),
        h('button', { type: 'button', class: 'fname cut', title: e.link ? `${e.name} → ${e.link}` : e.name, onclick: () => openEntry(e) }, e.name, e.link && h('span', { class: 'muted small' }, ' (atalho)')),
        h('span', { class: 'fs num' }, e.type === 'dir' ? '' : size(e.size)), h('span', { class: 'fm num' }, date(e.mtime)), h('span', { class: 'fo cut', title: `${e.owner}:${e.group} ${rwx(e.mode)}` }, e.owner));
    })), all.length > limit && h('div', { class: 'row morefiles' }, btn(`Mostrar mais (${all.length - limit} restantes)`, () => { limit += 1000; redraw(); })));
  [...box.childNodes].forEach((n) => n.nodeType === 3 && n.remove());
}

// ---- abrir ----
const ticket = async (paths) => (await post('files/ticket' + q({}), { paths })).url;
async function download(paths) {
  try { const a = h('a', { href: await ticket(paths), download: '' }); document.body.append(a); a.click(); a.remove(); } catch (e) { toast(e.message); }
}
async function openEntry(e) {
  const p = join(cur, e.name), k = kindOf(e);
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
  modal({ title: e.name, cancel: 'Fechar', body: h('div', { class: 'stack' }, h('p', { class: 'muted' }, `${size(e.size)}, modificado em ${date(e.mtime)}`), h('p', {}, 'Este tipo de arquivo não abre no painel.'), h('div', {}, btn([icon('download'), 'Baixar'], () => download([p]), 'main'))) });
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
function newItem() {
  const kind = field('Tipo', { tag: 'select', options: [['dir', 'Pasta'], ['file', 'Arquivo de texto']] }), name = field('Nome', { required: true, maxlength: 255 });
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
function props(e) {
  const path = join(cur, e.name), line = (k, v) => h('div', { class: 'item' }, h('span', { class: 'muted' }, k), h('span', { class: 'wrap' }, v));
  const boxes = [], cell = (bit, label) => { const c = h('input', { type: 'checkbox', 'aria-label': label, disabled: !e.mine }); c.checked = !!(e.mode & bit); boxes.push([bit, c]); return h('td', {}, c); };
  modal({
    title: e.name, action: e.mine ? 'Salvar permissões' : null, cancel: 'Fechar', body: h('div', { class: 'stack' },
      h('div', {}, line('Local', cur), e.type !== 'dir' && line('Tamanho', `${size(e.size)} (${e.size.toLocaleString('pt-BR')} bytes)`), line('Modificado', date(e.mtime)), line('Dono e grupo', `${e.owner}, ${e.group}`)),
      h('table', { class: 'perm' }, h('tr', {}, ['Permissões', 'Ler', 'Escrever', e.type === 'dir' ? 'Entrar' : 'Executar'].map((t) => h('th', {}, t))),
        [['Dono', 6], ['Grupo', 3], ['Outros', 0]].map(([t, s]) => h('tr', {}, h('td', {}, t), cell(4 << s, t + ': ler'), cell(2 << s, t + ': escrever'), cell(1 << s, t + ': ' + (e.type === 'dir' ? 'entrar' : 'executar'))))),
      !e.mine && h('p', { class: 'small muted' }, 'Só o dono do arquivo ou um administrador pode mudar as permissões.')),
    onsubmit: async () => { await post('files/chmod' + q({}), { path, mode: boxes.reduce((m, [bit, c]) => m | (c.checked ? bit : 0), 0) }); toast('Permissões salvas'); },
  });
}
function remove(sel) {
  const what = sel.length === 1 ? sel[0].name : count(sel.length);
  confirmar(`Excluir ${what}?`, `${sel.some((e) => e.type === 'dir' && !e.link) ? 'As pastas serão excluídas com tudo o que há dentro. ' : ''}Não há lixeira: a exclusão é definitiva.`, 'Excluir', async () => { quiet(await post('files/delete' + q({}), { paths: sel.map((e) => join(cur, e.name)) }), 'Excluído'); picked.clear(); });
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
async function paste() {
  if (clip.admin !== admin) return toast(clip.admin ? 'Estes itens foram escolhidos no modo administrador. Ligue o modo ou escolha de novo.' : 'Estes itens foram escolhidos fora do modo administrador. Desligue o modo ou escolha de novo.');
  const c = clip, dest = cur, url = 'files/transfer' + q({});
  const send = async (conflict) => { const r = await post(url, { paths: c.paths, path: dest, move: c.move, conflict }); if (r.conflicts) return r.conflicts; clip = null; quiet(r, c.move ? 'Movido' : 'Copiado'); return null; };
  try { const names = await send(''); if (names) ask(names, async (how) => { await send(how); }); } catch (e) { toast(e.message); }
}
function ask(names, fn, skip) {
  const s = field('O que fazer?', { tag: 'select', options: [['rename', 'Manter os dois (o novo ganha um número)'], ['replace', 'Substituir (pastas são unidas)'], ...(skip ? [['skip', 'Pular os que já existem']] : [])] });
  modal({ title: names.length === 1 ? 'Já existe um item com esse nome' : `${names.length} itens já existem aqui`, action: 'Continuar', body: h('div', { class: 'stack' }, h('p', { class: 'wrap' }, names.slice(0, 8).join(', ') + (names.length > 8 ? ` e mais ${names.length - 8}` : '')), s.el), onsubmit: () => fn(s.input.value) });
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
