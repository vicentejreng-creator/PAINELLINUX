import { h, btn, get, post, api, modal, confirmar, field, check, head, refresh, toast } from './app.js';

// Avisos no celular: por onde mandar (Telegram ou e-mail) e o que avisar.
const link = (href, text) => h('a', { href, target: '_blank', rel: 'noopener' }, text);
const when = (t) => new Date(t).toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });

const KINDS = [
  ['space', 'Disco enchendo', 'Quando um disco interno ou externo passar do limite abaixo, e de novo se quase acabar o espaço.'],
  ['health', 'Disco com defeito', 'Quando um disco der sinais de falha, enquanto ainda dá para copiar os arquivos, ou se desconectar sem ser ejetado.'],
  ['apps', 'Aplicativo parado', 'Quando um aplicativo parar sozinho. Se alguém o parar, não há aviso.'],
  ['backup', 'Falha no backup automático', 'Quando um backup agendado não terminar ou deixar algum arquivo de fora.'],
];

export async function alertsPage() {
  const a = await get('alerts'), ready = a.telegram || a.email;
  const on = check('Enviar avisos', a.on);
  const kinds = KINDS.map(([k, t, d]) => ({ k, c: check(h('span', {}, h('b', {}, t), h('small', { class: 'muted', style: { display: 'block' } }, d)), a.kinds[k]) }));
  const steps = [...new Set([70, 80, 85, 90, 95, a.limit])].sort((x, y) => x - y);
  const limit = field('Avisar quando o disco chegar a', { tag: 'select', options: steps.map((n) => [String(n), n + '% ocupado']), value: String(a.limit) });
  const all = [on.input, limit.input, ...kinds.map((x) => x.c.input)];
  const enable = () => { [limit.input, ...kinds.map((x) => x.c.input)].forEach((i) => { i.disabled = !on.input.checked; }); };
  const save = async () => {
    enable();
    try { await api('PUT', 'alerts', { on: on.input.checked, limit: +limit.input.value, kinds: Object.fromEntries(kinds.map((x) => [x.k, x.c.input.checked])) }); toast('Salvo.'); } catch (e) { toast(e.message); refresh(); }
  };
  all.forEach((i) => i.addEventListener('change', save)); enable();

  const channel = (key, name, text, info, open) => h('div', { class: 'item' },
    h('div', {}, h('div', { class: 'row' }, h('b', {}, name), info && h('span', { class: 'state ' + (info.error ? 'err' : 'on') }, info.error ? 'Com problema' : 'Conectado')),
      h('p', { class: 'small muted wrap' }, text), info?.error && h('p', { class: 'small', style: { color: 'var(--bad)' } }, `O último envio falhou: ${info.error}.`)),
    h('div', { class: 'row' }, info ? [
      btn('Testar', async (e) => { const b = e.currentTarget; b.disabled = true; try { await post(`alerts/${key}/test`); toast('Mensagem enviada. Confira no seu ' + (key === 'email' ? 'e-mail.' : 'Telegram.')); } catch (x) { toast(x.message); } refresh(); }),
      btn('Trocar', open),
      btn('Remover', () => confirmar(`Parar de avisar por ${name}?`, 'Os dados dessa conta serão apagados do painel. Você pode conectar de novo quando quiser.', 'Remover', () => api('DELETE', 'alerts/' + key)), 'danger')]
      : btn('Conectar', open, key === 'telegram' && !ready ? 'main' : '')));

  return [head('Avisos no celular', 'O servidor manda uma mensagem quando algo precisa da sua atenção.', btn('Voltar', () => { location.hash = 'ajustes'; })),
    h('div', { class: 'stack', style: { maxWidth: '640px' } },
      !ready && h('p', { class: 'note' }, 'Conecte o Telegram ou um e-mail para começar. Enquanto isso, nada é enviado.'),
      h('h2', {}, 'Por onde receber'),
      h('div', { class: 'card list' },
        channel('telegram', 'Telegram', a.telegram ? `Para ${a.telegram.chat}, pelo robô @${a.telegram.bot}.` : 'Gratuito e chega na hora, como uma conversa. Leva uns 3 minutos para configurar.', a.telegram, connectTelegram),
        channel('email', 'E-mail', a.email ? `Para ${a.email.to}, enviado por ${a.email.user}.` : 'Usa uma conta sua, como o Gmail, para enviar as mensagens.', a.email, () => connectEmail(a.email))),
      a.waiting > 0 && h('p', { class: 'note warn' }, a.waiting === 1 ? 'Há 1 mensagem esperando para ser enviada. O painel continua tentando.' : `Há ${a.waiting} mensagens esperando para serem enviadas. O painel continua tentando.`),
      h('h2', {}, 'O que avisar'),
      h('div', { class: 'card stack' }, on.el, h('hr', { class: 'rule' }), kinds.map((x) => [x.c.el, x.k === 'space' && h('div', { class: 'under' }, limit.el),
        x.k === 'health' && (!a.smart ? h('p', { class: 'small muted under' }, 'Falta o programa smartmontools neste servidor. Instale-o no terminal com: ', h('code', {}, 'sudo apt install smartmontools'))
          : a.noHealth.length > 0 && h('p', { class: 'small muted under' }, `Não informa a saúde, então não dá para avisar: ${a.noHealth.join(', ')}. Isso é comum em pen drives e em alguns adaptadores USB.`))])),
      h('p', { class: 'small muted' }, 'Cada problema é avisado uma vez, e o servidor avisa de novo quando ele se resolve. Um servidor desligado ou sem internet não consegue avisar na hora: as mensagens saem quando a conexão volta.'),
      h('h2', {}, 'Últimos avisos'),
      a.history.length ? h('div', { class: 'card list' }, a.history.map((x) => h('div', { class: 'item' }, h('div', {}, h('b', {}, x.title), h('p', { class: 'small muted wrap' }, x.text)), h('span', { class: 'small muted num' }, when(x.at))))) : h('p', { class: 'muted' }, 'Nenhum aviso até agora.'))];
}

function connectTelegram() {
  const token = field('Código do robô', { required: true, spellcheck: 'false', autocapitalize: 'none', placeholder: '123456789:AAE…' }, 'Guarde como uma senha: quem tem o código controla o robô.');
  modal({
    title: 'Conectar o Telegram', action: 'Continuar', body: h('div', { class: 'stack' },
      h('p', {}, 'Você vai criar um robô só seu, que manda as mensagens do servidor. É gratuito.'),
      h('ol', { class: 'steps' },
        h('li', {}, 'No Telegram, abra a conversa com o ', link('https://t.me/BotFather', '@BotFather'), ', o robô oficial que cria outros robôs. Confira o selo azul ao lado do nome.'),
        h('li', {}, 'Toque em ', h('b', {}, 'Iniciar'), ' e envie ', h('code', {}, '/newbot'), '.'),
        h('li', {}, 'Ele pede um nome. Escreva, por exemplo, ', h('b', {}, 'Meu servidor'), '.'),
        h('li', {}, 'Depois pede um nome de usuário, que precisa terminar em ', h('b', {}, 'bot'), ' e ser único. Por exemplo, ', h('b', {}, 'servidor_da_silva_bot'), '.'),
        h('li', {}, 'Ele responde com um código parecido com o do campo abaixo. Copie o código inteiro e cole aqui.')), token.el),
    onsubmit: async () => { const { bot } = await post('alerts/telegram/start', { token: token.input.value }); chooseChat(bot); },
  });
}

// Espera a pessoa escrever para o robô e pede que ela confirme o nome.
function chooseChat(bot) {
  const box = h('div', { class: 'stack' }), wait = h('p', { class: 'note', role: 'status' }, 'Esperando a sua mensagem ao robô…');
  let open = true, shown = '';
  box.append(wait);
  const d = modal({ title: 'Falta falar com o robô', cancel: 'Desistir', body: h('div', { class: 'stack' },
    h('p', {}, 'No celular, procure por ', h('b', { class: 'wrap' }, '@' + bot), ' no Telegram, abra a conversa e toque em ', h('b', {}, 'Iniciar'), '. Neste aparelho, você também pode ', link('https://t.me/' + bot, 'abrir a conversa por aqui'), '.'), box) });
  d.addEventListener('close', () => { open = false; });
  const pick = async (e, c) => {
    const b = e.currentTarget; b.disabled = true;
    try { await post('alerts/telegram', { chat: c.id }); d.close(); toast('Pronto! Uma mensagem de teste chegou no seu Telegram.'); refresh(); } catch (x) { toast(x.message); b.disabled = false; }
  };
  (async () => {
    while (open) {
      try {
        const cs = await get('alerts/telegram/chats');
        if (!open) return;
        const now = JSON.stringify(cs);
        if (now !== shown) {
          shown = now;
          box.replaceChildren(...(cs.length ? [h('p', {}, 'Mensagem recebida. Quem deve receber os avisos?'), ...cs.map((c) => h('div', { class: 'item' }, h('b', { class: 'wrap' }, c.name), btn(c.name.startsWith('grupo ') ? 'Enviar para este grupo' : 'Sou eu, enviar para cá', (e) => pick(e, c), 'main')))] : [wait]));
        }
      } catch (e) { shown = ''; box.replaceChildren(h('p', { class: 'note bad' }, e.message)); }
      await new Promise((r) => setTimeout(r, 3000));
    }
  })();
}

const MAIL = {
  gmail: ['Gmail', 'smtp.gmail.com', 587], yahoo: ['Yahoo', 'smtp.mail.yahoo.com', 465], icloud: ['iCloud', 'smtp.mail.me.com', 587], outro: ['Outro provedor', '', 587],
};
function connectEmail(cur) {
  const known = cur && Object.keys(MAIL).find((k) => MAIL[k][1] === cur.host);
  const prov = field('Provedor', { tag: 'select', options: Object.entries(MAIL).map(([k, v]) => [k, v[0]]), value: cur ? known || 'outro' : 'gmail' });
  const user = field('E-mail que envia', { type: 'email', required: true, value: cur?.user || '', autocomplete: 'off' });
  const pw = field('Senha de app', { type: 'password', required: !cur, autocomplete: 'new-password' }, cur ? 'Deixe em branco para manter a atual.' : null);
  const to = field('E-mail que recebe', { type: 'email', value: cur && cur.to !== cur.user ? cur.to : '', autocomplete: 'off' }, 'Deixe em branco para receber no mesmo endereço.');
  const host = field('Servidor de envio (SMTP)', { value: cur?.host || '', spellcheck: 'false' }), port = field('Porta', { type: 'number', min: 1, max: 65535, value: cur?.port || 587 }, 'Em geral 587 ou 465. A conexão é sempre protegida.');
  const help = h('div', { class: 'note stack', style: { gap: '6px' } }), own = h('div', { class: 'stack' }, host.el, port.el);
  const HELP = {
    gmail: ['O Gmail não aceita a sua senha normal aqui. Ele pede uma senha de app, feita só para o painel:', h('ol', { class: 'steps' },
      h('li', {}, 'Ligue a verificação em duas etapas na sua ', link('https://myaccount.google.com/security', 'Conta do Google'), ', se ainda não usa.'),
      h('li', {}, 'Abra ', link('https://myaccount.google.com/apppasswords', 'Senhas de app'), ', escreva ', h('b', {}, 'Painel Linux'), ' e crie.'),
      h('li', {}, 'Copie as 16 letras mostradas e cole abaixo.')), 'Se você trocar a senha do Google, será preciso criar outra senha de app.'],
    yahoo: ['Crie uma senha de app na segurança da sua conta do Yahoo e cole abaixo. A senha normal não funciona aqui.'],
    icloud: ['Crie uma senha específica de app em ', link('https://account.apple.com', 'account.apple.com'), ' e cole abaixo. Use o seu endereço @icloud.com.'],
    outro: ['Procure no site do seu provedor os dados de envio (SMTP). Contas Outlook e Hotmail não servem para enviar, porque a Microsoft não aceita mais senha nesse tipo de acesso, mas podem receber os avisos.'],
  };
  const draw = () => { const k = prov.input.value; help.replaceChildren(...HELP[k]); own.hidden = k !== 'outro'; host.input.required = k === 'outro'; };
  prov.input.addEventListener('change', draw); draw();
  modal({
    title: 'Avisos por e-mail', action: 'Testar e salvar', body: h('div', { class: 'stack' }, prov.el, help, user.el, pw.el, own, to.el),
    onsubmit: async () => {
      const m = MAIL[prov.input.value], custom = prov.input.value === 'outro';
      await post('alerts/email', { host: custom ? host.input.value : m[1], port: custom ? +port.input.value : m[2], user: user.input.value, password: pw.input.value, to: to.input.value || user.input.value });
      toast('Pronto! Uma mensagem de teste foi enviada. Se não aparecer, olhe também no spam.');
    },
  });
}
