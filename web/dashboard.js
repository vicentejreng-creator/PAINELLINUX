// Dashboard da tela Início. O nó é criado uma vez e atualizado no lugar, para
// que o ponto que a pessoa está lendo no gráfico não suma a cada atualização.
import { h, icon, size, gib, pct, uptime } from './app.js';

const SPAN = 15 * 60e3, W = 300, H = 100, NS = 'http://www.w3.org/2000/svg';
const whole = (v) => Math.round(v) + '%';
const speed = (v) => size(v) + '/s';
const dec = (v) => v.toLocaleString('pt-BR', { maximumFractionDigits: 2 });
const el = (tag, attrs) => { const e = document.createElementNS(NS, tag); for (const k in attrs) e.setAttribute(k, attrs[k]); return e; };
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));

// Topo do eixo em valores redondos: 1, 2 ou 5 vezes uma potência de 10.
function niceTop(v) {
  const p = 10 ** Math.floor(Math.log10(Math.max(v, 1e4))), n = Math.max(v, 1e4) / p;
  return (n <= 1 ? 1 : n <= 2 ? 2 : n <= 5 ? 5 : 10) * p;
}

// Gráfico dos últimos 15 minutos. series: [{ key, name }], no máximo duas.
// mini esconde os eixos, para a faixa compacta.
function chart(title, series, fmt, top, mini) {
  const paths = series.map((_, i) => [el('path', { class: 'area s' + i }), el('path', { class: 'line s' + i })]);
  const s = el('svg', { viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: 'none', 'aria-hidden': 'true' });
  s.append(el('path', { class: 'grid', d: `M0 0H${W}M0 ${H / 2}H${W}` }), el('path', { class: 'base', d: `M0 ${H}H${W}` }), ...paths.map((p) => p[0]), ...paths.map((p) => p[1]));
  const max = h('span', { class: 'tick' }), mid = h('span', { class: 'tick mid' });
  const cross = h('div', { class: 'cross', hidden: true }), tip = h('div', { class: 'tip', hidden: true });
  const plot = h('div', { class: 'plot', tabindex: '0', role: 'group' }, s, max, mid, cross, tip);
  let hist, limit = 100, at = null; // at: horário escolhido, em ms

  const x = (t) => 1 - (hist.t.at(-1) - t) / SPAN;
  function mark() {
    const on = at !== null && hist?.t.length > 0;
    cross.hidden = tip.hidden = !on;
    if (!on) return;
    let i = 0;
    hist.t.forEach((t, k) => { if (Math.abs(t - at) < Math.abs(hist.t[i] - at)) i = k; });
    const px = clamp(x(hist.t[i]), 0, 1);
    cross.style.left = px * 100 + '%';
    cross.replaceChildren(...series.map((q, k) => h('i', { class: 'dot s' + k, style: { top: (1 - clamp(hist[q.key][i] / limit, 0, 1)) * 100 + '%' } })));
    tip.replaceChildren(h('span', { class: 'muted' }, new Date(hist.t[i]).toLocaleTimeString('pt-BR')),
      ...series.map((q, k) => h('div', {}, h('i', { class: 'key s' + k }), h('b', {}, fmt(hist[q.key][i])), ' ', h('span', { class: 'muted' }, q.name))));
    const w = plot.clientWidth, tw = tip.offsetWidth, left = px * w + 12 + tw > w ? px * w - tw - 12 : px * w + 12;
    tip.style.left = clamp(left, 0, Math.max(0, w - tw)) + 'px';
  }
  const pick = (e) => {
    if (!hist?.t.length) return;
    const r = plot.getBoundingClientRect();
    at = hist.t.at(-1) - (1 - (e.clientX - r.left) / r.width) * SPAN; mark();
  };
  const clear = () => { at = null; mark(); };
  plot.addEventListener('pointermove', pick); plot.addEventListener('pointerdown', pick);
  plot.addEventListener('pointerleave', clear); plot.addEventListener('blur', clear);
  plot.addEventListener('keydown', (e) => {
    const step = { ArrowLeft: -15e3, ArrowRight: 15e3 }[e.key];
    if (e.key === 'Escape') return clear();
    if (!step || !hist?.t.length) return;
    e.preventDefault(); at = clamp((at ?? hist.t.at(-1)) + step, hist.t[0], hist.t.at(-1)); mark();
  });

  return {
    el: h('div', { class: 'chart' + (mini ? ' mini' : top ? '' : ' wide') }, plot, !mini && h('div', { class: 'xaxis' }, h('span', {}, 'há 15 min'), h('span', {}, 'agora'))),
    update(data) {
      hist = data;
      limit = top || niceTop(Math.max(0, ...series.flatMap((q) => hist[q.key])));
      max.textContent = fmt(limit); mid.textContent = fmt(limit / 2);
      series.forEach((q, k) => {
        // Uma pausa longa (servidor suspenso, por exemplo) vira um espaço vazio, não uma reta.
        const runs = [];
        hist.t.forEach((t, i) => {
          if (x(t) < 0) return;
          if (!runs.length || t - hist.t[i - 1] > 15e3) runs.push([]);
          runs.at(-1).push([(x(t) * W).toFixed(2), (H - clamp(hist[q.key][i] / limit, 0, 1) * H).toFixed(2)]);
        });
        const line = (r) => 'M' + r.map((p) => p.join(' ')).join('L');
        paths[k][0].setAttribute('d', runs.map((r) => `${line(r)}L${r.at(-1)[0]} ${H}L${r[0][0]} ${H}Z`).join(''));
        paths[k][1].setAttribute('d', runs.map(line).join(''));
      });
      const last = series.map((q) => `${q.name} ${hist.t.length ? fmt(hist[q.key].at(-1)) : 'sem medição'}`).join(', ');
      plot.setAttribute('aria-label', `${title}, últimos 15 minutos. Agora: ${last}. Use as setas para ver outros horários.`);
      mark();
    },
  };
}

const bar = (v, label) => h('div', { class: 'meter' + (v > 90 ? ' hot' : ''), role: 'meter', 'aria-label': label, 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-valuenow': Math.round(v) }, h('i', { style: { width: v + '%' } }));
const fact = (k, v) => h('div', { class: 'fact' }, h('span', { class: 'muted' }, k), h('span', { class: 'num' }, v));

function card(name, ic, extra) {
  const big = h('div', { class: 'big' }), sub = h('p', { class: 'small muted cut' }), body = h('div', { class: 'body' });
  return { el: h('section', { class: 'card metric' }, h('div', { class: 'row title' }, icon(ic), h('h2', {}, name)), h('div', {}, big, sub), extra, body), big, sub, body };
}
function flowCard(name, ic, series, ch) {
  const vals = series.map(() => h('b', { class: 'num' }));
  return {
    el: h('section', { class: 'card metric' }, h('div', { class: 'row title' }, icon(ic), h('h2', {}, name)),
      h('div', { class: 'legend' }, series.map((q, i) => h('span', {}, h('i', { class: 'key s' + i }), h('span', { class: 'muted' }, q.name), ' ', vals[i]))), ch.el),
    vals,
  };
}

// Quadro da faixa compacta: nome, valor, uma linha de detalhe e um gráfico ou barra.
function mini(name, ic, foot) {
  const big = h('b', { class: 'num' }), sub = h('p', { class: 'small muted cut' }), end = h('div', {}, foot);
  return { el: h('section', { class: 'card mini' }, h('div', { class: 'row between' }, h('div', { class: 'row title' }, icon(ic), h('h2', {}, name)), big), sub, end), big, sub, end };
}

let ui, open = localStorage.getItem('painel-detalhes') === '1';
function show() {
  ui.strip.hidden = open; ui.full.hidden = !open;
  ui.more.textContent = open ? 'Ver menos' : 'Ver detalhes'; ui.more.setAttribute('aria-expanded', String(open));
}
function build() {
  const use = [{ key: 'cpu', name: 'em uso' }], mem = [{ key: 'mem', name: 'em uso' }];
  const net = [{ key: 'rx', name: 'Recebendo' }, { key: 'tx', name: 'Enviando' }], io = [{ key: 'read', name: 'Lendo' }, { key: 'write', name: 'Gravando' }];
  const small = [chart('Uso do processador', use, whole, 100, true), chart('Uso da memória', mem, whole, 100, true), chart('Tráfego de rede', net, speed, 0, true)];
  const tiles = [mini('Processador', 'chip', small[0].el), mini('Memória', 'ram', small[1].el), mini('Disco', 'disk'), mini('Rede', 'globe', small[2].el)];
  const charts = [chart('Uso do processador', use, whole, 100), chart('Uso da memória', mem, whole, 100), chart('Tráfego de rede', net, speed), chart('Atividade dos discos', io, speed)];
  const cpu = card('Processador', 'chip', charts[0].el), ram = card('Memória', 'ram', charts[1].el), disk = card('Disco', 'disk');
  const flows = [flowCard('Rede', 'globe', net, charts[2]), flowCard('Atividade dos discos', 'pulse', io, charts[3])];
  const host = h('h1', { class: 'cut' }), about = h('p', { class: 'muted' }), clock = h('div', { class: 'clock num' }), date = h('p', { class: 'muted' });
  const more = h('button', { type: 'button', class: 'btn slim', onclick: () => { open = !open; localStorage.setItem('painel-detalhes', open ? '1' : '0'); show(); } });
  const strip = h('div', { class: 'strip' }, tiles.map((t) => t.el));
  const full = h('div', { class: 'full' }, h('div', { class: 'metrics' }, cpu.el, ram.el, disk.el), h('div', { class: 'metrics two' }, flows.map((f) => f.el)));
  const root = h('div', { class: 'dash' }, h('header', { class: 'row between' }, h('div', { style: { minWidth: 0 } }, host, about), h('div', { class: 'row when' }, h('div', {}, clock, date), more)), strip, full);
  return { root, charts: [...small, ...charts], tiles, strip, full, more, cpu, ram, disk, flows, host, about, clock, date };
}

// disks é a resposta de /api/storage; vazia quando não deu para listar.
export function dashboard(sys, disks) {
  if (!ui) { ui = build(); show(); }
  const now = new Date(), measured = sys.hist.t.length > 0;
  ui.host.textContent = sys.hostname || 'Servidor';
  ui.about.textContent = `${sys.os}, ligado há ${uptime(sys.uptime)}`;
  ui.clock.textContent = now.toLocaleTimeString('pt-BR', { hour: '2-digit', minute: '2-digit' });
  ui.date.textContent = now.toLocaleDateString('pt-BR', { weekday: 'long', day: 'numeric', month: 'long' });
  ui.charts.forEach((c) => c.update(sys.hist));

  const n = sys.cpuCores.length || sys.cores;
  ui.cpu.big.textContent = measured ? whole(sys.cpu) : 'Medindo…';
  ui.cpu.sub.textContent = sys.cpuModel || `${n} núcleos`; ui.cpu.sub.title = sys.cpuModel;
  ui.cpu.body.replaceChildren(
    h('div', { class: 'cores', role: 'img', 'aria-label': 'Uso por núcleo: ' + sys.cpuCores.map(whole).join(', ') }, sys.cpuCores.map((v, i) => h('div', { title: `Núcleo ${i + 1}: ${whole(v)}` }, h('i', { style: { height: v + '%' } })))),
    fact('Núcleos', n), sys.temp > 0 ? fact('Temperatura', Math.round(sys.temp) + ' °C') : '',
    fact('Carga média', sys.load.map(dec).join(' · ')));
  ui.cpu.body.lastChild.title = 'Tarefas usando ou esperando o processador, na média de 1, 5 e 15 minutos. Acima do número de núcleos, há fila.';

  const share = (v) => ({ width: pct(v, sys.memTotal) + '%' }), free = Math.max(0, sys.memTotal - sys.memUsed - sys.memCache);
  ui.ram.big.textContent = whole(pct(sys.memUsed, sys.memTotal));
  ui.ram.sub.textContent = `${gib(sys.memUsed)} de ${gib(sys.memTotal)} em uso`;
  ui.ram.body.replaceChildren(
    h('div', { class: 'split', role: 'img', 'aria-label': `Em uso ${gib(sys.memUsed)}, cache ${gib(sys.memCache)}, livre ${gib(free)}` }, h('i', { class: 'used', style: share(sys.memUsed) }), h('i', { class: 'cache', style: share(sys.memCache) })),
    fact([h('i', { class: 'swatch cache' }), 'Cache, liberado se faltar'], gib(sys.memCache)), fact([h('i', { class: 'swatch' }), 'Livre'], gib(free)),
    fact('Swap', sys.swapTotal ? `${gib(sys.swapUsed)} de ${gib(sys.swapTotal)}` : 'desativada'));

  const vols = disks.flatMap((d) => d.parts).filter((p) => p.total && p.size > 2e9 && !p.mounts.includes('/'));
  const inner = disks.filter((d) => !d.external).length, root = pct(sys.diskUsed, sys.diskUsed + sys.diskFree);
  const row = (name, used, left) => {
    const v = pct(used, used + left);
    return h('div', { class: 'vol' }, h('div', { class: 'row between' }, h('span', { class: 'cut', title: name }, name), h('span', { class: 'num small muted' }, (v > 90 ? 'Quase cheio, ' : '') + size(left) + ' livres')), bar(v, 'Espaço usado em ' + name));
  };
  ui.disk.big.textContent = whole(root);
  ui.disk.sub.textContent = `${size(sys.diskUsed)} de ${size(sys.diskUsed + sys.diskFree)} em uso no sistema`;
  ui.disk.body.replaceChildren(row('Sistema', sys.diskUsed, sys.diskFree), ...vols.slice(0, 4).map((p) => row(p.label || p.mounts[0], p.used, p.free)),
    disks.length ? fact('Discos no servidor', [[inner, 'interno'], [disks.length - inner, 'externo']].filter((d) => d[0]).map(([k, t]) => `${k} ${t}${k > 1 ? 's' : ''}`).join(', ')) : '',
    h('a', { class: 'small', href: '#discos' }, vols.length > 4 ? `Ver mais ${vols.length - 4} em Discos` : 'Gerenciar discos'));

  const [c, m, d, w] = ui.tiles, tight = vols.find((p) => pct(p.used, p.used + p.free) > 90);
  c.big.textContent = measured ? whole(sys.cpu) : '…';
  c.sub.textContent = `${n} núcleos` + (sys.temp > 0 ? `, ${Math.round(sys.temp)} °C` : '');
  m.big.textContent = ui.ram.big.textContent; m.sub.textContent = `${gib(sys.memUsed)} de ${gib(sys.memTotal)}`;
  d.big.textContent = whole(root); d.end.replaceChildren(bar(root, 'Espaço usado no sistema'));
  const alert = root > 90 ? 'Sistema quase cheio' : tight && `Quase cheio: ${tight.label || tight.mounts[0]}`;
  d.sub.textContent = alert || size(sys.diskFree) + ' livres'; d.sub.classList.toggle('alert', !!alert);
  w.big.textContent = '↓ ' + speed(sys.rxRate); w.sub.textContent = `↑ ${speed(sys.txRate)} enviando`;

  [[sys.rxRate, sys.txRate], [sys.readRate, sys.writeRate]].forEach((r, i) => r.forEach((v, k) => { ui.flows[i].vals[k].textContent = speed(v); }));
  return ui.root;
}
