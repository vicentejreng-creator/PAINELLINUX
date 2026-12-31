// Terminal web: um shell do usuário que entrou no painel. A saída chega por uma
// resposta contínua e as teclas vão em pedidos separados, sempre em ordem.
let term, fit, box, status, ctl, id, queue = '', sending = false, size = '';

export function closeTerminal() {
  ctl?.abort(); ctl = null; id = null; queue = '';
  term?.dispose(); term = null; box = null;
}

export async function terminalView({ h, btn, headers, expired }) {
  const { Terminal } = await import('./vendor/xterm.mjs'), { FitAddon } = await import('./vendor/addon-fit.mjs');
  // A tela é guardada para o terminal continuar aberto ao visitar outras páginas.
  if (box) return box;
  if (!document.getElementById('xterm-css')) {
    const css = h('link', { id: 'xterm-css', rel: 'stylesheet', href: 'vendor/xterm.css' });
    await new Promise((ok) => { css.onload = css.onerror = ok; document.head.append(css); });
  }
  term = new Terminal({
    cursorBlink: true, fontSize: 14, scrollback: 5000, fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, "DejaVu Sans Mono", monospace',
    theme: { background: '#0d1719', foreground: '#d6e1ec', cursor: '#6cb2f7', cursorAccent: '#0d1719', selectionBackground: '#2b5580',
      // Azul no lugar do verde padrão, que aparece no nome do usuário e em alguns comandos.
      green: '#3f9be8', brightGreen: '#8fd0ff' },
  });
  fit = new FitAddon(); term.loadAddon(fit);
  const post = (path, body) => fetch(`/api/terminal/${id}/${path}`, { method: 'POST', headers: headers(), body });
  const end = (msg) => {
    if (!ctl) return;
    ctl = null; id = null; queue = '';
    status.replaceChildren(h('span', {}, msg), btn('Abrir outro terminal', connect, 'main')); status.hidden = false;
  };
  async function flush() {
    if (sending) return;
    sending = true;
    try {
      while (queue && id) {
        const part = queue; queue = '';
        // Textos longos vão em partes, dentro do limite de cada pedido.
        for (let i = 0; i < part.length && id;) {
          let n = Math.min(part.length, i + 100000);
          if (n < part.length && /[\uD800-\uDBFF]/.test(part[n - 1])) n--;
          const r = await post('input', part.slice(i, n)); i = n;
          if (r.status === 401) return expired();
        }
      }
    } catch { /* a queda da conexão aparece pela saída */ } finally { sending = false; }
  }
  async function resize() {
    const s = term.cols + 'x' + term.rows;
    if (!id || s === size) return;
    size = s;
    try { await post('resize', JSON.stringify({ cols: term.cols, rows: term.rows })); } catch { /* idem */ }
  }
  async function connect() {
    status.hidden = true; term.reset(); fit.fit(); term.focus();
    const mine = new AbortController(), screen = term; ctl = mine; size = term.cols + 'x' + term.rows;
    let msg = 'O terminal foi encerrado.';
    try {
      const r = await fetch('/api/terminal', { method: 'POST', headers: headers(), body: JSON.stringify({ cols: term.cols, rows: term.rows }), signal: mine.signal });
      if (r.status === 401) return expired();
      if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || 'erro ' + r.status);
      id = r.headers.get('X-Terminal'); resize(); flush();
      for (const rd = r.body.getReader(); ;) {
        const { done, value } = await rd.read();
        if (done) break;
        // Espera a tela desenhar antes de ler mais, para saídas enormes não travarem o navegador.
        await new Promise((ok) => screen.write(value, ok));
      }
    } catch (e) { msg = e instanceof TypeError ? 'A conexão com o servidor caiu.' : e.message; }
    if (ctl === mine) end(msg);
  }
  term.onData((d) => { if (ctl) { queue += d; if (id) flush(); } });
  term.onResize(resize);

  const host = h('div', { class: 'term' });
  status = h('div', { class: 'note row between', role: 'status', hidden: true });
  box = h('div', { class: 'stack' }, status, host);
  let started = false;
  // O tamanho em linhas e colunas só é conhecido com a tela visível.
  new ResizeObserver(() => {
    if (!host.isConnected || !host.clientWidth || !term) return;
    if (!started) { started = true; term.open(host); connect(); } else fit.fit();
  }).observe(host);
  return box;
}

addEventListener('beforeunload', (e) => { if (ctl) e.preventDefault(); });
