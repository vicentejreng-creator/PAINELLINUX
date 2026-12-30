// Aplica o tema antes de a tela aparecer. O padrão é escuro; a escolha feita em
// Ajustes (dark, light ou auto) fica guardada neste navegador.
(() => {
  const system = matchMedia('(prefers-color-scheme: light)');
  const saved = () => localStorage.getItem('painel-tema') || 'dark';
  const apply = () => { const t = saved(); document.documentElement.dataset.theme = t === 'auto' ? (system.matches ? 'light' : 'dark') : t; };
  system.addEventListener('change', apply);
  window.painelTema = { get: saved, set(t) { localStorage.setItem('painel-tema', t); apply(); } };
  apply();
})();
