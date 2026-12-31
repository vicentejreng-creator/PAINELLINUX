// Unidades de rede: pastas de outros computadores e NAS, abertas em Arquivos.
import { h, icon, btn, size, toast, api, get, post, modal, field, check, follow } from './app.js';

export const networkUnits = () => get('network').then((r) => r.units, () => []);
const plain = (s) => s.normalize('NFD').replace(/[\u0300-\u036f]/g, '').replace(/[^A-Za-z0-9_-]+/g, '-').replace(/^[-_]+|-+$/g, '').slice(0, 40);
const lastPart = (a) => { const p = a.replace(/^smb:/i, '').split(/[\\/]+/).filter(Boolean); return p.length > 1 ? plain(p.at(-1)) : ''; };

export async function networkDialog(changed) {
  let r; try { r = await get('network'); } catch (x) { return toast(x.message); }
  const d = modal({ title: 'Unidades de rede', cancel: 'Fechar', wide: true, body: h('div', { class: 'stack' },
    r.units.length ? h('div', {}, r.units.map((u) => h('div', { class: 'item' },
      h('div', {}, h('b', {}, u.name), h('div', { class: 'facts' }, h('span', { class: 'state ' + (u.state === 'on' ? 'on' : 'err') }, u.state === 'on' ? 'Conectada' : u.state ? 'Desligada' : 'Conectando'), h('span', { class: 'wrap' }, u.address), u.state === 'on' && u.total > 0 && h('span', { class: 'num' }, `${size(u.free)} livres de ${size(u.total)}`), u.readOnly && h('span', {}, 'somente leitura')), u.state !== 'on' && u.error && h('p', { class: 'small' }, u.error[0].toUpperCase() + u.error.slice(1))),
      h('div', { class: 'row' },
        u.state === 'on' ? btn('Abrir', () => { d.close(); changed(u.dir); }) : btn('Tentar agora', async (e) => { const b = e.currentTarget; b.disabled = true; try { await post(`network/${u.id}/connect`); toast(u.name + ' conectada'); } catch (x) { toast(x.message); } d.close(); changed(); networkDialog(changed); }),
        btn('Configurar', () => { d.close(); mapDrive(u, changed); }), btn('Desconectar', () => { d.close(); removeUnit(u, changed); }, 'danger')))))
      : h('p', { class: 'muted' }, 'Nenhuma unidade de rede.'),
    h('div', {}, btn([icon('plus'), 'Mapear unidade de rede'], () => { d.close(); mapDrive(null, changed); }, 'main'))) });
}

export async function removeUnit(u, changed) {
  const b = await get('backup').catch(() => null);
  modal({ title: `Desconectar ${u.name}?`, action: 'Desconectar', danger: true, body: h('div', { class: 'stack' }, h('p', {}, 'Ela sai do painel e a senha guardada é apagada. Os arquivos continuam no outro computador.'),
    b?.config.disk === 'rede:' + u.id && h('p', { class: 'note warn' }, 'O backup é guardado nesta unidade. Sem ela, ele vai falhar até você escolher outro lugar.')),
  onsubmit: async () => { await api('DELETE', 'network/' + u.id); toast(u.name + ' desconectada'); changed(); } });
}

// u é a unidade a mudar, ou null para uma nova.
export async function mapDrive(u, changed) {
  let r; try { r = await get('network'); } catch (x) { return toast(x.message); }
  if (!r.installed) {
    modal({ title: 'Mapear unidade de rede', action: 'Instalar', body: h('div', { class: 'stack' }, h('p', {}, 'Para abrir pastas de outros computadores, este servidor precisa de dois programas do Linux: cifs-utils e smbclient.'), h('p', { class: 'muted' }, 'A instalação é feita uma vez só, usa a internet e leva cerca de um minuto.')),
      onsubmit: async () => { follow(await post('network/install'), 'Instalado. Agora informe a pasta.', (ok, d) => { if (ok && d.open) { d.close(); mapDrive(u, changed); } }); } });
    return;
  }
  const address = field('Endereço da pasta', { required: true, value: u?.address || '', placeholder: '\\\\192.168.0.10\\Fotos', spellcheck: 'false', autocapitalize: 'none' }, 'O mesmo endereço que você usaria no Windows. Se não souber o nome da pasta, escreva só o computador e use o botão abaixo.');
  const login = u ? (u.domain ? u.domain + '\\' : '') + (u.user || '') : '';
  const user = field('Usuário do outro computador', { value: login, spellcheck: 'false', autocapitalize: 'none' }, 'Deixe vazio se a pasta abre sem senha.');
  const pass = field(u?.password ? 'Senha (deixe vazio para manter a atual)' : 'Senha', { type: 'password', autocomplete: 'new-password' }, 'No Windows, é a senha da conta, e não o PIN.');
  const name = field('Nome no painel', { required: true, maxlength: 41, value: u?.name || '', readonly: !!u }, u ? 'O nome não muda, porque aplicativos e backups podem usar esta pasta.' : 'Letras sem acento, números, - e _.');
  const all = check('Todas as contas deste servidor podem abrir', u?.all || false), ro = check('Somente leitura', u?.readOnly || false);
  let typed = !!u;
  name.input.addEventListener('input', () => { typed = true; });
  const suggest = () => { if (!typed) name.input.value = lastPart(address.input.value); };
  address.input.addEventListener('input', suggest);
  const found = h('div', { class: 'stack', role: 'status' }), creds = () => ({ id: u?.id || '', address: address.input.value, user: user.input.value, password: pass.input.value });
  const look = btn([icon('search'), 'Ver as pastas deste computador'], async () => {
    look.disabled = true; found.replaceChildren(h('p', { class: 'small muted' }, 'Procurando…'));
    try {
      const l = await post('network/shares', creds());
      found.replaceChildren(...(l.shares.length ? [h('div', { class: 'row', style: { gap: '6px' } }, l.shares.map((s) => btn([icon('folder'), s], () => { address.input.value = `\\\\${l.host}\\${s}`; suggest(); }, 'chip')))] : [h('p', { class: 'small muted' }, 'Este computador não mostra nenhuma pasta compartilhada para este usuário.')]));
    } catch (x) { found.replaceChildren(h('p', { class: 'note bad' }, x.message)); } finally { look.disabled = false; }
  });
  modal({ title: u ? 'Configurar ' + u.name : 'Mapear unidade de rede', action: u ? 'Salvar' : 'Conectar', body: h('div', { class: 'stack' }, address.el, user.el, pass.el, h('div', {}, look), found, name.el, all.el, ro.el,
    h('p', { class: 'small muted' }, 'Ela se conecta sozinha quando o servidor liga e quando o outro computador volta. A senha fica guardada no servidor, onde só o administrador lê.')),
  onsubmit: async () => {
    const x = await post('network', { ...creds(), name: name.input.value.trim(), all: all.input.checked, readOnly: ro.input.checked });
    toast(u ? 'Unidade salva' : 'Unidade conectada'); changed(u ? '' : x.path);
  } });
}
