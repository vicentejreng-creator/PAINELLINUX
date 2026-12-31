import { h, btn, icon, get, post, modal, field, toast } from './app.js';
import { closeTerminal } from './terminal.js';

// Usuários do Linux, dentro de Ajustes: criar contas e trocar senhas.
export { usersCard, changeOwn };

const LEVELS = {
  comum: ['Comum', 'Usa os próprios arquivos e o terminal. Discos e sistema só para consulta.'],
  docker: ['Docker', 'Também instala e controla aplicativos. Quem controla o Docker consegue, na prática, mexer em todo o servidor.'],
  admin: ['Administrador', 'Pode tudo no painel e no servidor, inclusive criar usuários e formatar discos.'],
};

function passwords(min, label = 'Senha nova') {
  const props = { type: 'password', required: true, autocomplete: 'new-password', minlength: min, maxlength: 200 };
  const a = field(label, props, `Pelo menos ${min} caracteres.`), b = field('Repita a senha', props);
  const show = h('input', { type: 'checkbox', onchange: (e) => { a.input.type = b.input.type = e.target.checked ? 'text' : 'password'; } });
  return {
    els: [a.el, b.el, h('label', { class: 'c' }, show, h('span', {}, 'Mostrar a senha'))],
    value() { if (a.input.value !== b.input.value) throw new Error('as duas senhas não são iguais'); return a.input.value; },
  };
}
const separate = () => h('p', { class: 'small muted' }, 'A senha de rede, das pastas compartilhadas, é separada e não muda aqui.');

function create({ levels, minPassword }) {
  const name = field('Nome de usuário', { required: true, maxlength: 32, pattern: '[a-z][a-z0-9_\\-]*', autocapitalize: 'none', spellcheck: 'false', placeholder: 'maria' }, 'Letras minúsculas sem acento, números, - e _.');
  const pw = passwords(minPassword, 'Senha');
  const pick = levels.map((k) => { const i = h('input', { type: 'radio', name: 'nivel', value: k }); i.checked = k === 'comum'; return i; });
  modal({
    title: 'Novo usuário', action: 'Criar usuário', body: h('div', { class: 'stack' }, name.el, pw.els,
      h('div', { class: 'choice', role: 'radiogroup', 'aria-label': 'O que essa pessoa pode fazer' }, h('b', {}, 'O que essa pessoa pode fazer'),
        pick.map((i) => h('label', {}, i, h('span', {}, LEVELS[i.value][0], h('small', {}, LEVELS[i.value][1]))))),
      h('p', { class: 'small muted' }, 'A conta é criada no próprio Linux, com uma pasta pessoal em /home.')),
    onsubmit: async () => {
      const level = pick.find((i) => i.checked).value;
      const r = await post('users', { name: name.input.value, password: pw.value(), level });
      toast(r.level === level ? `Usuário ${r.name} criado. Ele já pode entrar no painel.` : `Usuário ${r.name} criado, mas as regras deste servidor deram a ele o nível ${LEVELS[r.level][0]}.`);
    },
  });
}

function reset(u, min) {
  const pw = passwords(min);
  modal({
    title: `Trocar a senha de ${u.name}`, action: 'Trocar senha', body: h('div', { class: 'stack' }, pw.els,
      h('p', { class: 'small muted' }, `${u.name} sai do painel em todos os aparelhos e entra de novo com a senha nova.${u.problem ? ' Se a conta estava bloqueada, ela volta a funcionar.' : ''}`), separate()),
    onsubmit: async () => { await post(`users/${encodeURIComponent(u.name)}/password`, { password: pw.value() }); toast(`Senha de ${u.name} trocada.`); },
  });
}

// Troca a senha de quem está usando o painel. setToken guarda a sessão nova.
function changeOwn(user, setToken) {
  const cur = field('Senha atual', { type: 'password', required: true, autocomplete: 'current-password', maxlength: 500 }), pw = passwords(8);
  modal({
    title: 'Trocar a minha senha', action: 'Trocar senha', body: h('div', { class: 'stack' },
      h('input', { type: 'text', name: 'username', autocomplete: 'username', value: user, hidden: true }), cur.el, pw.els,
      h('p', { class: 'small muted' }, 'Ela vale para o painel e para o servidor. Outros aparelhos saem do painel, e o terminal aberto aqui é encerrado.'), separate()),
    onsubmit: async () => {
      const r = await post('password', { current: cur.input.value, password: pw.value() });
      closeTerminal(); setToken(r.token); toast('Senha trocada.');
    },
  });
}

async function usersCard(own) {
  const r = await get('users');
  return h('div', { class: 'stack' }, h('div', { class: 'row between' }, h('h2', {}, 'Usuários'), btn([icon('plus'), 'Novo usuário'], () => create(r), 'slim')),
    h('div', { class: 'card list' }, r.users.map((u) => h('div', { class: 'item' },
      h('div', {}, h('div', { class: 'row' }, h('b', { class: 'wrap' }, u.name), u.me && h('span', { class: 'pill sys' }, 'você')),
        h('div', { class: 'facts' }, h('span', {}, LEVELS[u.level][0]), u.problem && h('span', { class: 'state err' }, u.problem))),
      btn('Trocar senha', () => (u.me ? own() : reset(u, r.minPassword)), 'slim', { 'aria-label': `Trocar a senha de ${u.name}` })))));
}
