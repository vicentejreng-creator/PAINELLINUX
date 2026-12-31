// Desligar, reiniciar e atualizar o servidor, dentro de Ajustes, e os avisos da tela Início.
import { h, icon, btn, toast, api, get, post, modal, field, refresh, getToken, act } from './app.js';

const when = (d) => new Date(d).toLocaleString('pt-BR', { weekday: 'short', day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
const VERB = { poweroff: 'Desligar', reboot: 'Reiniciar' };
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// O painel perde as sessões ao reiniciar. O recado sobrevive ao recarregamento.
const LATER = 'painel-recado';
const said = sessionStorage.getItem(LATER);
if (said) { sessionStorage.removeItem(LATER); setTimeout(() => toast(said), 300); }
function reload(msg) { sessionStorage.setItem(LATER, msg); location.reload(); }

async function runID() {
  try {
    const r = await fetch('/api/status', { signal: AbortSignal.timeout(4000), cache: 'no-store' });
    return r.ok ? (await r.json()).run : null;
  } catch { return null; }
}

// ---- desligar e reiniciar ----
const pad = (n) => String(n).padStart(2, '0');
const local = (d) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
// O horário mostrado parte do tempo que falta, e não do relógio do servidor.
const target = (s) => Math.round((Date.now() + s.in * 1000) / 60e3) * 60e3;

async function askPower(action) {
  let st;
  try { st = await get('power'); } catch (e) { return toast(e.message); }
  const verb = VERB[action], radio = (value, title, hint, on) => {
    const input = h('input', { type: 'radio', name: 'quando', value, onchange: () => sync() }); input.checked = on;
    return { input, el: h('label', {}, input, h('span', {}, title, h('small', {}, hint))) };
  };
  const now = radio('agora', 'Agora', action === 'reboot' ? 'Volta em alguns minutos.' : 'Os aplicativos param.', true), later = radio('hora', 'Marcar horário', 'Uma vez só, no dia e hora escolhidos.');
  const at = field('Dia e hora', { type: 'datetime-local', value: local(new Date(Date.now() + 3600e3)), min: local(new Date()), max: local(new Date(Date.now() + 30 * 864e5)) });
  const sync = () => { at.el.hidden = !later.input.checked; busy.hidden = later.input.checked; };
  const busy = h('p', { class: 'note warn' }, st.updating ? 'Há uma atualização em andamento. Espere ela terminar.' : 'Em andamento, e será interrompido: ' + st.running.join(', ') + '.');
  const hasBusy = st.updating || st.running.length > 0;
  const d = modal({
    title: verb + ' o servidor', action: verb, danger: true,
    body: h('div', { class: 'stack' }, h('div', { class: 'choice' }, h('div', {}, now.el, later.el)), at.el, hasBusy && busy,
      action === 'poweroff' && h('p', { class: 'small muted' }, 'Depois de desligado, ele só volta a ligar pelo botão do próprio aparelho.'),
      st.schedule && h('p', { class: 'note' }, `Já está marcado: ${VERB[st.schedule.action].toLowerCase()} em ${when(target(st.schedule))}. Um horário novo substitui esse.`)),
    onsubmit: async () => {
      if (later.input.checked) {
        const secs = Math.round((new Date(at.input.value) - Date.now()) / 1000);
        if (!(secs >= 30)) throw new Error('escolha um horário que ainda não passou');
        await post('power', { action, in: secs });
        toast(`${verb}: marcado para ${when(at.input.value)}`); return;
      }
      const run = await runID();
      await post('power', { action, force: st.running.length > 0 });
      waitPower(action, run);
    },
  });
  sync();
  return d;
}

function curtain(title, text) {
  const p = h('p', { class: 'muted', role: 'status' }, text);
  document.querySelectorAll('dialog').forEach((d) => d.close());
  document.getElementById('app').replaceChildren(h('div', { class: 'login' }, h('div', { class: 'card empty' }, icon('power'), h('h1', {}, title), p)));
  return p;
}
async function waitPower(action, before) {
  if (action === 'poweroff') { curtain('Servidor desligando', 'Para ligar de novo, use o botão do aparelho.'); return; }
  const p = curtain('Reiniciando o servidor', 'Esta tela volta sozinha quando ele estiver pronto.');
  for (let i = 0; ; i++) {
    await sleep(3000);
    const id = await runID();
    if (id && id !== before) return reload('Servidor reiniciado.');
    if (i === 100) p.textContent = 'Está demorando mais que o normal. Se ele não voltar, confira o aparelho.';
  }
}

const cancelPower = act(() => api('DELETE', 'power'), 'Horário cancelado');

// ---- atualizações ----
const STATES = { painel: 'Atualizar o painel', sistema: 'Atualizar o sistema' };

// Mostra o registro da atualização em andamento. O painel pode reiniciar no meio.
async function followUpdate() {
  const pre = h('pre'), st = h('p', { role: 'status' }, 'Em andamento. Você pode fechar esta janela, a atualização continua. Não desligue o servidor.');
  let open = true;
  const d = modal({ title: 'Atualização', wide: true, cancel: 'Fechar', body: h('div', { class: 'stack' }, st, pre) });
  d.addEventListener('close', () => { open = false; });
  for (;;) {
    let r, t;
    try { r = await fetch('/api/updates/task', { headers: { Authorization: 'Bearer ' + getToken() }, cache: 'no-store' }); t = await r.json(); } catch { r = null; }
    if (r?.status === 401) return reload('O painel reiniciou por causa da atualização. Entre de novo; o resultado está em Ajustes.');
    if (r?.ok) {
      d.querySelector('h2').textContent = STATES[t.kind] || 'Atualização';
      const bottom = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
      if (pre.textContent !== t.output) { pre.textContent = t.output; if (bottom) pre.scrollTop = pre.scrollHeight; }
      if (t.state !== 'running') {
        const ok = t.state === 'ok';
        st.className = 'note' + (ok ? '' : ' bad'); st.textContent = ok ? 'Pronto, tudo atualizado.' : 'Não deu certo: ' + t.error + '.';
        if (!open) toast(st.textContent);
        return refresh();
      }
    } else st.textContent = 'O painel está reiniciando. Aguarde…';
    await sleep(1500);
  }
}

const start = (kind) => async () => { await post('updates/' + kind); followUpdate(); };

function askSystem(s) {
  const docker = s.packages.some((p) => /^(docker|containerd|runc)/.test(p.name));
  modal({
    title: 'Atualizar o sistema', wide: true, action: 'Atualizar', onsubmit: start('system'),
    body: h('div', { class: 'stack' }, h('p', {}, 'Os pacotes abaixo serão atualizados. Nenhum programa é removido, e as suas configurações são mantidas.'),
      docker && h('p', { class: 'note warn' }, 'O Docker está na lista: os aplicativos param por alguns instantes.'),
      h('div', { class: 'pkgs' }, s.packages.map((p) => h('div', {}, h('b', { class: 'wrap' }, p.name), h('span', { class: 'small muted wrap' }, p.from ? `${p.from} → ${p.to}` : `${p.to} (novo)`), p.security && h('span', { class: 'pill sys' }, 'Segurança'))))),
  });
}
function askPanel(p) {
  modal({
    title: 'Atualizar o painel para a ' + p.latest, action: 'Atualizar', onsubmit: start('panel'),
    body: h('div', { class: 'stack' }, h('p', {}, 'O painel reinicia e pede para você entrar de novo. Os aplicativos continuam ligados. Se a versão nova não abrir, a atual volta sozinha.'),
      p.notes && h('details', {}, h('summary', {}, 'O que mudou'), h('pre', {}, p.notes))),
  });
}

const row = (title, text, ...right) => h('div', { class: 'item' }, h('div', {}, h('b', {}, title), h('p', { class: 'small muted' }, text)), h('div', { class: 'row' }, right));

export async function serverCards(os) {
  const [pw, u] = await Promise.all([get('power'), get('updates')]), s = u.system, p = u.panel, busy = u.task.state === 'running';
  const n = s.packages.length, extra = s.kept ? ` ${plural(s.kept, 'pacote ficou retido', 'pacotes ficaram retidos')} pelo sistema.` : '';
  const sys = n ? plural(n, 'pacote para atualizar', 'pacotes para atualizar') + (s.security ? `, ${s.security} de segurança.` : '.') + extra : s.checked ? 'Tudo em dia.' + extra : 'Ainda não verificado.';
  const pan = !p.enabled ? `Versão ${p.current}. A busca de versões novas está desligada.` : p.available ? `Versão ${p.latest} disponível. A atual é a ${p.current}.` : p.checked ? `Versão ${p.current}. ${p.latest ? 'É a mais nova.' : 'Nenhuma outra foi publicada.'}` : `Versão ${p.current}. Ainda não verificado.`;
  const last = [p.checked, s.checked].filter(Boolean).sort().at(-1);
  const see = async (ev) => { const b = ev.currentTarget; b.disabled = true; b.textContent = 'Procurando…'; try { await post('updates/check'); refresh(); } catch (e) { toast(e.message); b.disabled = false; b.textContent = 'Procurar agora'; } };
  return [
    h('h2', { class: 'sec' }, 'Atualizações'),
    u.task.state === 'error' && h('p', { class: 'note bad' }, `A última atualização ${u.task.kind === 'painel' ? 'do painel' : 'do sistema'} não deu certo: ${u.task.error}. `, btn('Ver registro', followUpdate, 'slim')),
    h('div', { class: 'card list' },
      row('Painel Linux', p.error ? p.error[0].toUpperCase() + p.error.slice(1) + '.' : pan, p.available && btn('Atualizar', () => askPanel(p), 'main', { disabled: busy })),
      row(os, s.error ? `${sys} Atenção: ${s.error}.` : sys, n > 0 && btn('Atualizar', () => askSystem(s), 'main', { disabled: busy })),
      h('div', { class: 'item' }, h('span', { class: 'small muted' }, last ? `Verificado em ${when(last)}. O painel procura sozinho duas vezes por dia.` : 'O painel procura sozinho duas vezes por dia.'), busy ? btn('Acompanhar', followUpdate) : btn('Procurar agora', see))),
    s.reboot && h('p', { class: 'note warn' }, 'Reinicie o servidor para concluir uma atualização do sistema.'),
    h('h2', { class: 'sec' }, 'Ligar e desligar'),
    pw.schedule && h('div', { class: 'note warn row between' }, h('span', {}, `${VERB[pw.schedule.action]}: marcado para ${when(target(pw.schedule))}.`), btn('Cancelar horário', cancelPower, 'slim')),
    h('div', { class: 'row' }, btn([icon('restart'), 'Reiniciar'], () => askPower('reboot')), btn([icon('power'), 'Desligar'], () => askPower('poweroff'), 'danger')),
    h('h2', { class: 'sec' }, 'Servidor'),
  ];
}

// Uma linha na tela Início, só quando há algo a fazer.
export async function notices() {
  let pw, u;
  try { [pw, u] = await Promise.all([get('power'), get('updates')]); } catch { return null; }
  const n = u.system.packages.length, news = [u.panel.available && `painel ${u.panel.latest}`, n > 0 && plural(n, 'pacote do sistema', 'pacotes do sistema')].filter(Boolean);
  const settings = (t) => btn(t, () => { location.hash = 'ajustes'; }, 'slim');
  const rows = [
    pw.schedule && h('div', { class: 'note warn row between' }, h('span', {}, `${VERB[pw.schedule.action]} o servidor: marcado para ${when(target(pw.schedule))}.`), btn('Cancelar', cancelPower, 'slim')),
    u.task.state === 'running' ? h('div', { class: 'note row between' }, h('span', {}, 'Atualização em andamento. Não desligue o servidor.'), btn('Acompanhar', followUpdate, 'slim'))
      : u.system.reboot ? h('div', { class: 'note row between' }, h('span', {}, 'Reinicie o servidor para concluir uma atualização.'), settings('Ver'))
        : news.length > 0 && h('div', { class: 'note row between' }, h('span', {}, 'Atualizações disponíveis: ' + news.join(' e ') + '.'), settings('Ver')),
  ].filter(Boolean);
  return rows.length ? h('div', { class: 'stack notices' }, rows) : null;
}

export function appNote(u) {
  if (!u?.available) return null;
  return h('p', { class: 'note' }, 'Há versão nova de ', u.images.join(', '), '. Use Atualizar para instalar. Os dados são mantidos.');
}
