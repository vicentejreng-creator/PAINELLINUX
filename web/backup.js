// Backup: cópia das pastas e aplicativos para outro disco, e a volta deles.
import { mapDrive } from './network.js';
import { h, icon, btn, iconBtn, size, meter, pct, toast, api, get, post, modal, confirmar, field, check, follow, head, refresh } from './app.js';

const DAYS = ['Dom', 'Seg', 'Ter', 'Qua', 'Qui', 'Sex', 'Sáb'];
const when = (t) => new Date(t).toLocaleString('pt-BR', { weekday: 'short', day: '2-digit', month: '2-digit', year: 'numeric', hour: '2-digit', minute: '2-digit' });
const files = (n) => (n === 1 ? '1 arquivo' : `${n.toLocaleString('pt-BR')} arquivos`);
const STATUS = { ok: ['on', 'Deu certo'], warn: ['busy', 'Terminou com avisos'], error: ['err', 'Não deu certo'], canceled: ['', 'Cancelado'] };
const q = (o) => '?' + new URLSearchParams(o);

let seen = null, sets = [], setsError = '', disk = '', showAll = false;

export async function backupPage() {
  const b = await get('backup'), c = b.config, ready = !!c.disk, last = b.history.find((x) => x.kind === 'backup');
  if (!disk || !b.disks.some((d) => d.uuid === disk)) disk = b.disks.some((d) => d.uuid === c.disk) ? c.disk : b.disks[0]?.uuid || '';
  // Ler as versões acorda o disco, então só quando algo mudou.
  const key = [disk, b.history[0]?.finished].join();
  if (disk && !b.running && seen !== key) {
    try { sets = await get('backup/versions' + q({ disk })); setsError = ''; } catch (e) { sets = []; setsError = e.message; }
    seen = key;
  }
  if (!disk) { sets = []; seen = null; }
  const run = async () => { try { follow(await post('backup/run'), 'Backup concluído.'); refresh(); } catch (e) { toast(e.message); } };
  return [head('Backup', 'Cópia das suas pastas e aplicativos em outro disco ou computador.', ready && !b.running && btn('Fazer backup agora', run, 'main')),
    h('div', { class: 'stack' },
      b.running && running(b.running),
      ready ? summary(b, c, last) : intro(b),
      (sets.length > 0 || setsError || ready) && versions(b, c))];
}

function intro(b) {
  return h('div', { class: 'card empty' }, h('h2', {}, 'Nenhum backup configurado'),
    h('p', { class: 'muted' }, 'Escolha o que copiar e onde guardar: um disco interno ou externo, ou uma unidade de rede. Nada é formatado: a cópia fica numa pasta própria e os seus outros arquivos continuam lá.'),
    b.disks.length ? btn('Configurar o backup', () => configure(b), 'main')
      : [h('p', { class: 'note' }, 'Não encontrei nenhum disco além do disco do sistema. Conecte o HD externo ou mapeie uma pasta de outro computador.'), h('div', { class: 'row' }, btn('Ver os discos', () => { location.hash = 'discos'; }), btn('Mapear unidade de rede', () => mapDrive(null, refresh)))]);
}

function running(r) {
  const p = pct(r.bytes, r.total);
  return h('div', { class: 'card stack' },
    h('div', { class: 'row between' }, h('div', {}, h('h2', {}, r.kind === 'restore' ? 'Restaurando' : 'Backup em andamento'), h('p', { class: 'muted wrap' }, r.phase)),
      h('div', { class: 'row' }, r.job && btn('Ver detalhes', () => follow({ job: r.job }, 'Concluído.')), btn('Cancelar', () => confirmar('Cancelar?', r.kind === 'restore' ? 'O que já foi gravado numa pasta continua lá. Um aplicativo só é trocado no final, então ele não fica pela metade.' : 'As versões anteriores continuam guardadas. Só esta cópia é descartada.', 'Cancelar agora', () => api('DELETE', 'backup/run')), 'danger'))),
    r.total > 0 && [meter(p, 'Andamento'), h('p', { class: 'small muted num' }, `${size(r.bytes)} de ${size(r.total)}, ${files(r.files)}`)]);
}

function summary(b, c, last) {
  const line = (k, ...v) => h('div', { class: 'item' }, h('span', { class: 'muted' }, k), h('span', { class: 'wrap' }, v));
  const d = b.disks.find((x) => x.uuid === c.disk), days = c.days.length === 7 ? 'Todos os dias' : c.days.map((x) => DAYS[x]).join(', ');
  const what = [c.allApps ? 'todos os aplicativos' : c.apps.length === 1 ? '1 aplicativo' : c.apps.length > 1 && c.apps.length + ' aplicativos', c.folders.length === 1 ? '1 pasta' : c.folders.length > 1 && c.folders.length + ' pastas'].filter(Boolean).join(' e ');
  const s = last && STATUS[last.status];
  return h('div', { class: 'stack' },
    !d && h('p', { class: 'note bad' }, c.disk.startsWith('rede:') ? `A unidade de rede do backup (${c.name}) não está conectada. Confira se o outro computador está ligado.` : `O disco de backup (${c.name}) não está conectado.`),
    h('div', { class: 'card list' },
      line('Último backup', last ? [h('span', { class: 'state ' + s[0] }, s[1]), ', ' + when(last.finished)] : 'ainda não foi feito'),
      last && h('div', { class: 'item', style: { gridTemplateColumns: 'minmax(0,1fr)', borderTop: 0, paddingTop: 0 } }, h('p', { class: 'small muted wrap' }, last.message),
        last.warnings?.length > 0 && h('details', {}, h('summary', {}, 'Ver avisos'), h('ul', { class: 'small wrap' }, last.warnings.map((w) => h('li', {}, w))))),
      line('Automático', c.enabled ? `${days}, às ${c.time}` : 'desligado'), b.next && line('Próximo', when(b.next)),
      line('O que entra', what), line('Onde fica', d ? `${d.title}, ${size(d.free)} livres` : c.name), line('Versões guardadas', `até ${c.keep}`),
      h('div', { class: 'item' }, h('span'), btn('Configurar', () => configure(b), '', { disabled: !b.disks.length }))));
}

function versions(b, c) {
  const pick = b.disks.length > 1 && h('select', { 'aria-label': 'Onde estão as cópias', style: { width: 'auto' }, onchange: (e) => { disk = e.target.value; showAll = false; refresh(); } }, b.disks.map((d) => h('option', { value: d.uuid, selected: d.uuid === disk }, d.title)));
  const list = sets.map((s) => {
    const shown = showAll ? s.versions : s.versions.slice(0, 7);
    return h('div', { class: 'stack' }, !s.mine && h('p', { class: 'note' }, `Cópias feitas por outra instalação do painel, no servidor ${s.host}.`), s.error && h('p', { class: 'note bad' }, s.error),
      h('div', { class: 'card list' }, shown.map((v) => h('div', { class: 'item' }, h('div', {}, h('b', {}, when(v.started)), h('div', { class: 'facts num' }, h('span', {}, files(v.files)), h('span', {}, size(v.bytes)), v.warnings?.length > 0 && h('span', { class: 'state busy', title: v.warnings.join('\n') }, 'com avisos'))), btn('Restaurar', () => chooseItem(s, v), '', { disabled: !!b.running }))),
        s.versions.length > shown.length && h('div', { class: 'item' }, btn(`Mostrar as outras ${s.versions.length - shown.length}`, () => { showAll = true; refresh(); }))));
  });
  return h('div', { class: 'stack' }, h('div', { class: 'row between' }, h('h2', { class: 'sec' }, 'Versões para restaurar'), pick),
    setsError ? h('p', { class: 'note bad' }, setsError) : list.length ? list : h('div', { class: 'card empty muted' }, !c.disk ? 'Nenhuma cópia aqui.' : b.disks.some((d) => d.uuid === c.disk) ? 'As cópias aparecem aqui depois do primeiro backup.' : 'Ligue o disco ou o computador do backup para ver as cópias guardadas nele.'));
}

// ---- restaurar ----

function chooseItem(s, v) {
  const apps = [...new Set(v.roots.filter((r) => r.app).map((r) => r.app))], folders = v.roots.map((r, i) => ({ ...r, i })).filter((r) => !r.app);
  const old = (r) => r.error && h('span', {}, 'cópia de uma data anterior');
  const d = modal({
    title: 'Restaurar de ' + when(v.started), cancel: 'Fechar', wide: true, body: h('div', { class: 'stack' },
      apps.length > 0 && [h('h3', {}, 'Aplicativos'), h('div', { class: 'card list', style: { boxShadow: 'none', background: 'var(--soft)' } }, apps.map((a) => {
        const mine = v.roots.filter((r) => r.app === a), title = v.titles?.[a] || a;
        return h('div', { class: 'item' }, h('div', {}, h('b', {}, title), h('div', { class: 'facts num' }, h('span', {}, size(mine.reduce((n, r) => n + r.bytes, 0))), old(mine.find((r) => r.error) || {}))), btn('Restaurar', () => { d.close(); restoreApp(s, v, a, title); }));
      }))],
      folders.length > 0 && [h('h3', {}, 'Pastas'), h('div', { class: 'card list', style: { boxShadow: 'none', background: 'var(--soft)' } }, folders.map((r) => h('div', { class: 'item' }, h('div', {}, h('b', { class: 'wrap' }, r.path), h('div', { class: 'facts num' }, h('span', {}, files(r.files)), h('span', {}, size(r.bytes)), old(r))),
        h('div', { class: 'row' }, btn('Abrir', () => { d.close(); browse(s, v, r); }), btn('Restaurar tudo', () => { d.close(); restoreFolder(s, v, r, '', r.path); })))))]),
  });
}

function restoreApp(s, v, app, title) {
  modal({
    title: `Restaurar ${title}?`, danger: true, action: 'Restaurar', body: h('div', { class: 'stack' },
      h('p', {}, `As configurações e os dados do aplicativo voltam a ser os de ${when(v.started)}.`),
      h('p', { class: 'note warn' }, 'O que foi gravado nele depois dessa data será perdido.'),
      h('p', { class: 'small muted' }, 'A cópia é conferida antes da troca. Se algo falhar, o aplicativo fica como está agora.')),
    onsubmit: async () => follow(await post('backup/restore', { disk, set: s.set, version: v.id, app }), title + ' restaurado.'),
  });
}

function restoreFolder(s, v, root, path, title) {
  const opt = (value, label, small, on) => { const input = h('input', { type: 'radio', name: 'onde', value }); input.checked = on; return h('label', {}, input, h('span', {}, label, h('small', {}, small))); };
  const box = h('fieldset', { class: 'choice', style: { border: 0, padding: 0, margin: 0 } }, h('div', {},
    opt('copia', 'Em uma cópia separada', 'Fica ao lado do original, com a data no nome. Nada é alterado.', true),
    opt('original', 'No lugar original', 'Substitui o que mudou. Arquivos novos continuam lá.', false)));
  modal({
    title: 'Restaurar', action: 'Restaurar', body: h('div', { class: 'stack' }, h('p', { class: 'wrap' }, h('b', {}, title), ', como estava em ' + when(v.started) + '.'), box),
    onsubmit: async () => follow(await post('backup/restore', { disk, set: s.set, version: v.id, root: root.i, path, original: box.querySelector(':checked').value === 'original' }), 'Restaurado. O endereço está abaixo.'),
  });
}

function browse(s, v, root) {
  const box = h('div', { class: 'card list picker', style: { boxShadow: 'none' } }), crumbs = h('div', { class: 'row crumbs' });
  let here = '';
  const go = async (path) => {
    let r; try { r = await get('backup/browse' + q({ disk, set: s.set, version: v.id, root: root.i, path })); } catch (e) { return toast(e.message); }
    here = path;
    const parts = path ? path.split('/') : [];
    crumbs.replaceChildren(h('button', { type: 'button', class: 'crumb', onclick: () => go('') }, root.path), ...parts.map((p, i) => h('button', { type: 'button', class: 'crumb', onclick: () => go(parts.slice(0, i + 1).join('/')) }, p)));
    r.items.sort((a, b) => (b.type === 'd') - (a.type === 'd') || a.name.localeCompare(b.name, 'pt-BR', { numeric: true }));
    box.replaceChildren(...r.items.map((e) => h('div', { class: 'item' }, h('div', { class: 'row', style: { flexWrap: 'nowrap', minWidth: 0 } }, icon(e.type === 'd' ? 'folder' : 'file'),
      h('div', { style: { minWidth: 0 } }, e.type === 'd' ? h('button', { type: 'button', class: 'fname wrap', onclick: () => go(e.path) }, e.name) : h('span', { class: 'wrap' }, e.name), h('div', { class: 'facts num' }, e.type === 'f' && h('span', {}, size(e.size)), h('span', {}, new Date(e.mtime).toLocaleString('pt-BR', { dateStyle: 'short', timeStyle: 'short' }))))),
      btn('Restaurar', () => { d.close(); restoreFolder(s, v, root, e.path, e.name); }, 'slim'))));
    if (!r.items.length) box.append(h('p', { class: 'muted', style: { padding: '14px 0' } }, 'Pasta vazia.'));
    if (r.more) box.append(h('p', { class: 'muted', style: { padding: '14px 0' } }, `Mostrando os primeiros ${r.items.length} itens. Para trazer os outros, restaure a pasta inteira.`));
  };
  const d = modal({ title: 'Arquivos de ' + when(v.started), wide: true, cancel: 'Fechar', body: h('div', { class: 'stack' }, crumbs, box), action: 'Restaurar esta pasta', onsubmit: async () => { restoreFolder(s, v, root, here, here || root.path); } });
  go('');
}

// ---- configurar ----

function pickFolder(done) {
  const box = h('div', { class: 'card list picker', style: { boxShadow: 'none' } }), title = h('p', { class: 'wrap' });
  let here = '/home';
  const go = async (path) => {
    let r; try { r = await get('files' + q({ path, admin: 1 })); } catch (e) { return toast(e.message); }
    here = path; title.replaceChildren('Pasta escolhida: ', h('code', {}, path));
    const dirs = r.entries.filter((e) => e.type === 'dir' && !e.name.startsWith('.')).sort((a, b) => a.name.localeCompare(b.name, 'pt-BR', { numeric: true }));
    const row = (name, to, ic) => h('button', { type: 'button', class: 'pickrow', onclick: () => go(to) }, icon(ic), h('span', { class: 'wrap' }, name));
    box.replaceChildren(...[path !== '/' && row('Voltar uma pasta', path.slice(0, path.lastIndexOf('/')) || '/', 'up'), ...dirs.map((e) => row(e.name, (path === '/' ? '' : path) + '/' + e.name, 'folder'))].filter(Boolean));
  };
  modal({ title: 'Escolher pasta', action: 'Usar esta pasta', body: h('div', { class: 'stack' }, title, box), onsubmit: async () => done(here) });
  go(here);
}

async function configure(b) {
  const c = structuredClone(b.config), known = b.disks.some((d) => d.uuid === c.disk);
  const target = field('Onde guardar as cópias', { tag: 'select', options: [...(c.disk && !known ? [[c.disk, c.name + ' (desconectado)']] : []), ...b.disks.map((d) => [d.uuid, `${d.title}, ${d.mount ? size(d.free) + ' livres' : size(d.size)}${d.network ? ', na rede' : d.external ? ', externo' : ', interno'}`])], value: c.disk || (b.disks.find((d) => d.external) || b.disks[0]).uuid }, 'Nada é formatado. As cópias ficam na pasta painel-backup. Para guardar em outro computador ou NAS, mapeie antes a unidade de rede em Arquivos.');
  const warn = h('p', { class: 'note', hidden: true });
  const folders = h('div', { class: 'stack', style: { gap: '6px' } }), apps = h('div', { class: 'stack', style: { gap: '10px' } });
  const drawFolders = () => folders.replaceChildren(...(c.folders.length ? c.folders.map((f) => h('div', { class: 'row between who', style: { padding: '4px 6px 4px 14px', flexWrap: 'nowrap' } }, h('span', { class: 'wrap' }, f), iconBtn('trash', 'Tirar ' + f, () => { c.folders = c.folders.filter((x) => x !== f); drawFolders(); }))) : [h('p', { class: 'small muted' }, 'Nenhuma pasta escolhida.')]));
  const all = check('Todos, inclusive os que você instalar depois', c.allApps);
  let list = [];
  const drawApps = () => {
    const on = new Set(c.apps);
    apps.replaceChildren(...list.map((a) => {
      const k = check(a.title || a.name, all.input.checked || on.has(a.name)); k.input.disabled = all.input.checked;
      k.input.addEventListener('change', () => { c.apps = k.input.checked ? [...c.apps, a.name] : c.apps.filter((x) => x !== a.name); });
      return h('div', {}, k.el, a.error ? h('p', { class: 'small', style: { color: 'var(--bad)', marginLeft: '28px' } }, a.error) : a.skip.length > 0 && h('p', { class: 'small muted wrap', style: { marginLeft: '28px' } }, 'Não entra: ', a.skip.map((s) => `${s.path} (${s.why})`).join('; ')));
    }));
    if (!list.length) apps.replaceChildren(h('p', { class: 'small muted' }, 'Nenhum aplicativo instalado pelo painel.'));
  };
  const loadApps = async () => { try { list = await get('backup/apps' + q({ disk: target.input.value })); drawApps(); } catch (e) { apps.replaceChildren(h('p', { class: 'note bad' }, e.message)); } };
  const onDisk = () => { const w = b.disks.find((d) => d.uuid === target.input.value)?.warning; warn.hidden = !w; warn.textContent = w || ''; apps.replaceChildren(h('p', { class: 'small muted' }, 'Carregando…')); loadApps(); };
  target.input.addEventListener('change', onDisk);
  all.input.addEventListener('change', drawApps);
  const auto = check('Fazer sozinho', c.disk ? c.enabled : true), time = field('Horário', { type: 'time', value: c.time, required: true });
  const days = h('div', { class: 'row', role: 'group', 'aria-label': 'Dias da semana', style: { gap: '6px' } }, DAYS.map((n, i) => h('button', { type: 'button', class: 'btn chip', 'aria-pressed': String(c.days.includes(i)), onclick: (e) => { const on = c.days.includes(i); c.days = on ? c.days.filter((x) => x !== i) : [...c.days, i]; e.currentTarget.setAttribute('aria-pressed', String(!on)); } }, n)));
  const plan = h('div', { class: 'stack' }, days, time.el, zoneNote(b.zone));
  const showPlan = () => { plan.hidden = !auto.input.checked; }; auto.input.addEventListener('change', showPlan); showPlan();
  const keep = field('Quantas versões guardar', { type: 'number', min: 1, max: 365, required: true, value: c.keep }, 'Ao passar disso, a mais antiga é apagada. Só o que mudou ocupa espaço novo.');
  const sec = (t, ...k) => h('div', { class: 'stack', style: { gap: '10px' } }, h('h3', {}, t), k);
  drawFolders(); onDisk();
  modal({
    title: 'Configurar o backup', action: 'Salvar', body: h('div', { class: 'stack', style: { gap: '22px' } }, h('div', { class: 'stack' }, target.el, warn),
      sec('Pastas', folders, h('div', {}, btn([icon('plus'), 'Acrescentar pasta'], () => pickFolder((p) => { if (!c.folders.includes(p)) c.folders.push(p); drawFolders(); })))),
      sec('Aplicativos', h('p', { class: 'small muted' }, 'Cada aplicativo é desligado enquanto os dados dele são copiados e volta sozinho. A primeira cópia é a mais demorada.'), all.el, apps),
      sec('Quando', auto.el, plan), keep.el),
    onsubmit: async () => {
      await api('PUT', 'backup', { ...c, disk: target.input.value, allApps: all.input.checked, enabled: auto.input.checked, time: time.input.value || c.time, keep: +keep.input.value });
      disk = target.input.value; toast('Configuração do backup salva');
    },
  });
}
function zoneNote(zone) {
  const m = -new Date().getTimezoneOffset(), mine = (m < 0 ? '-' : '+') + String(Math.floor(Math.abs(m) / 60)).padStart(2, '0') + ':' + String(Math.abs(m) % 60).padStart(2, '0');
  return mine !== zone && h('p', { class: 'note' }, `O relógio do servidor está em outro fuso (UTC${zone}). O horário vale pelo relógio dele.`);
}
