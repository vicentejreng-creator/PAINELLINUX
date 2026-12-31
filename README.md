# Painel Linux

Painel web para gerenciar Docker e discos em servidores Debian e derivados
(Ubuntu, Linux Mint, Raspberry Pi OS, LMDE e outros). É um único programa, sem
banco de dados, para processadores amd64, arm64 e armhf.

## O que faz

- **Início:** aplicativos instalados e uma faixa com processador, memória, disco e rede. **Ver detalhes** abre o dashboard completo: processador (total e por núcleo, temperatura e carga), memória, espaço em disco, rede e atividade dos discos, com gráficos dos últimos 15 minutos.
- **Loja:** mais de 40 aplicativos prontos (Jellyfin, Immich, Nextcloud, Home Assistant, DDNS e outros) ou o seu próprio `docker-compose.yml`. A lista vem deste repositório e cresce sem atualizar o painel.
- **Docker:** ligar, parar, reiniciar, remover e ver logs de qualquer container do servidor, além de imagens e volumes.
- **Arquivos:** navegar, enviar (arrastando ou por botão), baixar, editar textos, copiar, mover, renomear, excluir (com lixeira), buscar em todas as pastas, extrair ZIP, mudar permissões e abrir fotos, vídeos, músicas e PDF. Cada pessoa vê e altera só o que o usuário Linux dela pode; quem tem sudo pode ligar o modo administrador. O botão direito (ou o botão `⋯`) abre as opções de cada item, com as propriedades.
- **Compartilhar na rede:** abrir uma pasta do servidor no Windows, Mac ou Linux, com usuário e senha.
- **Unidades de rede:** abrir no painel pastas de outros computadores e NAS, como o "Mapear unidade de rede" do Windows.
- **Terminal:** um terminal do servidor no navegador, aberto como o usuário que entrou, sem precisar de um servidor SSH.
- **Atualizações:** aviso quando um aplicativo, o painel ou o sistema tem versão nova, com um botão para atualizar cada um.
- **Ligar e desligar:** desligar ou reiniciar o servidor, na hora ou em um horário marcado.
- **Backup:** copiar as pastas escolhidas e os aplicativos para outro disco ou para uma unidade de rede, em dia e hora marcados, e restaurar pela tela.
- **Discos:** montar, desmontar, formatar (ext4, exFAT, NTFS), ejetar USB, montar ao ligar e ver a saúde (SMART).
- **Baias de HDs por USB:** cada HD volta sempre para a mesma pasta, mesmo com as letras trocadas ou com a baia ligada depois do servidor. Dá para ejetar um HD só ou todos juntos.
- **Avisos no celular:** mensagem por Telegram ou e-mail quando um disco enche ou dá sinais de defeito, ou quando um aplicativo para sozinho.

## Instalar

Copie o arquivo `painel-linux-VERSAO.tar.gz` para o servidor e execute:

```sh
tar xzf painel-linux-*.tar.gz
cd painel-linux-*/
sudo ./install.sh
```

O instalador mantém o Docker que já existir; se não houver, instala. No final
ele mostra o endereço. O painel usa a porta 80, então basta abrir `http://IP-DO-SERVIDOR`;
se ela já estiver ocupada, ele usa a 8088. Entre com o mesmo usuário e senha do Linux.

Para atualizar, repita os passos com a versão nova; a porta que você já usa não muda. Para remover:
`sudo apt remove painel-linux`. Aplicativos e dados continuam no servidor.

## Comandos úteis

| Para | Comando |
| --- | --- |
| Trocar ou redefinir uma senha sem o painel | `sudo passwd USUARIO` |
| Dar acesso só ao Docker | `sudo usermod -aG docker USUARIO` |
| Tornar administrador | `sudo usermod -aG sudo USUARIO` |
| Ver o registro do painel | `sudo journalctl -u painel-linux` |
| Ver ou mudar a porta, se o painel não abrir | `painel-linux porta` ou `sudo painel-linux porta 8088` |
| Ativar HTTPS | editar `/etc/default/painel-linux` e `sudo systemctl restart painel-linux` |

## A porta do painel

Mude em **Ajustes**, no botão ao lado da porta (só administradores). O painel passa a
atender nas duas portas e pede que você abra o endereço novo. Só então fica com ele;
sem essa confirmação em 2 minutos, por exemplo por causa de um firewall, continua na
porta antiga.

Se outro programa ocupar a porta escolhida, o painel abre na 8088 (ou na próxima
livre) e avisa em Ajustes. O Nginx Proxy Manager precisa da porta 80: antes de
instalá-lo, mude a do painel.

## Lixeira, busca e ZIP

- **Lixeira:** o que se exclui em **Arquivos** vai para a lixeira de quem excluiu e pode ser restaurado. O espaço só é liberado ao excluir de vez; nada é apagado sozinho. Cada disco guarda os seus itens: na pasta pessoal, em `~/.local/share/Trash`; nos outros discos, em `.Trash-UID`, na raiz. É o mesmo padrão dos ambientes gráficos do Linux. O modo administrador usa a lixeira do root. O que for excluído pela rede (Windows) ou pelo terminal não passa pela lixeira.
- **Busca:** digite no campo **Buscar** e tecle Enter para procurar em todas as pastas que o seu usuário Linux pode abrir. Não diferencia acentos nem maiúsculas, aceita várias palavras e modelos como `*.pdf`. Procura pelo nome, não pelo conteúdo, e deixa de fora as lixeiras e as cópias do **Backup**.
- **ZIP:** **Extrair aqui** cria uma pasta ao lado do ZIP, sem substituir nada. ZIPs com senha e outros formatos (RAR, 7z) não são aceitos.

## Atualizar, desligar e reiniciar

Tudo fica em **Ajustes**, só para administradores. O painel procura novidades duas
vezes por dia, e o botão **Procurar agora** faz isso na hora.

- **Aplicativos:** os que têm versão nova mostram **Versão nova** na tela Início. O painel compara a imagem em uso com a publicada na mesma etiqueta (`latest`, por exemplo), sem baixar nada. Trocar de etiqueta, como de `postgres:16` para `postgres:17`, continua sendo uma edição do docker-compose. Imagens de registros com senha não são conferidas.
- **Sistema:** o botão faz o mesmo que `apt upgrade`: não remove programas e mantém as configurações que você mudou. Passar para uma nova edição do Debian (da 13 para a 14) não é feito pelo painel.
- **Painel:** baixa a última versão publicada neste repositório, confere o arquivo e instala. Se o programa novo não ficar de pé, o anterior volta sozinho.
- A atualização roda fora do painel e continua se você fechar a página. O registro fica em `/var/lib/painel-linux/atualizacao/registro`.
- O horário marcado vale uma vez. Se o servidor reiniciar antes, ele é esquecido. `sudo shutdown -c` também cancela.

Para desligar a busca de versões do painel, use `PAINEL_UPDATE_URL=off` em `/etc/default/painel-linux`.

## Compartilhar pastas na rede

Em **Arquivos**, clique com o botão direito na pasta e escolha **Compartilhar na
rede** (só administradores). Na primeira vez, o painel instala o Samba. Depois, abra
no Windows o endereço mostrado, como `\\192.168.0.9\TESTE`.

- Cada pessoa entra com o usuário do Linux e uma **senha de rede**, criada ao compartilhar. Ela é separada da senha do Linux: trocar ou bloquear uma não muda a outra. Para retirar a senha de rede de alguém: `sudo smbpasswd -x USUARIO`.
- As permissões do Linux continuam valendo: quem só pode ler a pasta no servidor também só lê pela rede.
- Escolha **Somente leitura** para as pessoas verem e copiarem sem alterar nada.
- Uma **pasta pública** abre para qualquer pessoa da rede, sem senha, e todas agem como o dono da pasta. O Windows 11 atual bloqueia acesso sem senha: nele, use o usuário `publico` e a senha mostrada pelo painel. Essa conta só serve para pastas públicas e some quando a última deixa de ser compartilhada.
- Enquanto existir uma pasta pública, um Windows sem conta neste servidor entra como convidado, e pode recusar as outras pastas sem pedir a senha. Nesse caso, use **Mapear unidade de rede** com credenciais diferentes.
- O painel guarda os compartilhamentos em `/etc/samba/painel-linux.conf` e só acrescenta uma linha ao seu `smb.conf`. Se o Samba foi instalado pelo painel e o `smb.conf` ainda era o original, ele é trocado por um mais simples, sem compartilhar impressoras nem pastas pessoais. A versão anterior fica em `smb.conf.painel-backup`.
- Não abra a porta 445 na internet.

## Unidades de rede

Em **Arquivos**, use **Mapear unidade de rede** (só administradores) e informe o
endereço da pasta, como `\\192.168.0.10\Fotos`, e o usuário e a senha do outro
computador. Se não souber o nome da pasta, escreva só o computador e use **Ver as
pastas deste computador**. A unidade aparece em `/mnt/NOME` e serve também para o
**Backup** e para os aplicativos.

- Funciona com Windows, NAS, Mac e Linux que compartilhem por SMB 2 ou 3. O SMB 1, antigo e inseguro, não é usado.
- Ela se conecta sozinha quando o servidor liga e quando o outro computador volta. Os aplicativos ligados que a usam são reiniciados nesse momento.
- Se o outro computador for desligado, a unidade aparece como desligada, sem atrasar a partida do servidor. Se ele recusar a senha, o painel para de tentar, para não bloquear a conta.
- Só a conta que mapeou vê os arquivos, a não ser que você marque **Todas as contas deste servidor podem abrir**. Administradores e aplicativos que rodam como root sempre conseguem.
- Se o número do computador na rede mudar, atualize o endereço em **Configurar**. Reservar um número fixo no roteador evita isso.
- Excluir manda para a lixeira, em `.Trash-UID`, dentro da própria unidade.
- A senha fica em `/var/lib/painel-linux/rede/`, que só o root lê, e nunca volta para a tela.

## Avisos no celular

Em **Ajustes**, **Avisos no celular** (só administradores), conecte o Telegram ou um
e-mail, escolha o que quer receber e use **Testar**. A tela explica cada passo.

- O espaço dos discos é conferido a cada 5 minutos, a saúde a cada hora (sem acordar um disco em repouso) e os aplicativos a cada 30 segundos.
- Cada problema gera um aviso, e outro quando se resolve ou piora. Um aplicativo que alguém parou não gera aviso.
- Sem internet, as mensagens esperam por até 3 dias.
- O código do robô e a senha do e-mail ficam em `/var/lib/painel-linux/alerts.json`, que só o root lê, e nunca voltam para a tela. O e-mail só é enviado por conexão protegida.
- As mensagens passam pelo Telegram ou pelo seu provedor de e-mail e levam o nome do servidor, dos discos e dos aplicativos.

## Backup

Em **Backup** (só administradores), escolha onde guardar (disco interno, externo ou unidade de rede), as pastas, os aplicativos e o
horário. O disco não é formatado: tudo fica na pasta `painel-backup` dele, e o resto
do disco não é tocado. Serve em ext4, NTFS e exFAT; em FAT32, arquivos de 4 GB ou mais ficam de fora.

- Cada backup é uma versão completa, mas só o que mudou é copiado. O painel guarda as últimas 7 (ou quantas você escolher) e apaga as mais antigas.
- Numa unidade de rede, o outro computador precisa estar ligado no horário. A conta usada precisa poder alterar os arquivos da pasta.
- O painel só aceita um disco ou computador diferente daquele onde as pastas estão. Se o disco estiver conectado e desmontado, ele o monta para a cópia e desmonta no fim.
- De cada aplicativo entram o `docker-compose.yml`, a pasta de dados e os volumes. Ele é desligado durante a cópia, porque um banco de dados copiado enquanto grava pode não abrir depois. Pastas de mídia, como a de filmes, não entram sozinhas: acrescente em **Pastas**.
- O que está na lixeira não entra na cópia das pastas.
- Se uma pasta sumir ou aparecer vazia (disco desmontado, por exemplo), o painel avisa e mantém a cópia anterior dela.
- Se o servidor estava desligado no horário, o backup é feito quando ele ligar.
- **Restaurar uma pasta** ou um arquivo cria uma cópia ao lado do original ou grava no lugar dele. **Restaurar um aplicativo** troca os dados atuais pelos da versão escolhida.
- Num servidor novo, instale o painel, conecte o disco e abra **Backup**: as cópias do servidor antigo aparecem lá.
- As cópias não são criptografadas. Em NTFS e exFAT, que não guardam as permissões do Linux, quem tem conta no servidor consegue abri-las.
- Os arquivos da cópia mais nova podem ser abertos em qualquer computador, em `painel-backup/SERVIDOR/atual`. Não mude nada ali.

## Usuários e permissões

O painel não tem contas próprias: usa as contas locais do Linux, e cada uma pode
nele o que já pode no servidor.

| Conta no Linux | No painel |
| --- | --- |
| root, ou quem pode virar root pelo `sudo` | tudo |
| quem acessa o Docker (grupo `docker`) | aplicativos e Docker; discos só para consulta |
| as demais | uso do sistema e discos, só para consulta |

Todas têm o terminal, com as permissões da própria conta. Uma mudança de grupo,
de `sudo` ou de senha vale na hora, e trocar a senha desconecta as sessões abertas.
Em **Ajustes**, cada pessoa troca a própria senha, informando a atual, e quem é
administrador cria usuários e troca a senha dos outros. As contas são criadas no
próprio Linux, com pasta em `/home`. Contas do sistema e o root não aparecem ali.
Contas sem senha, bloqueadas, vencidas ou com shell `nologin` não entram.
O grupo `docker` dá, na prática, poder de root no servidor, dentro ou fora do painel.

## Segurança

- O painel roda como root, porque monta discos e controla o Docker. **Use só na rede local ou por VPN e não abra a porta do painel na internet.** Sem certificado configurado, a senha do Linux e o que você digita no terminal trafegam sem criptografia na rede.
- Discos do sistema, com swap, com os dados do Docker ou em LVM, RAID ou ZFS não podem ser formatados.
- Formatar exige digitar o nome do disco. O painel recusa se o disco tiver mudado desde que a tela abriu ou se algum container o estiver usando.
- Desinstalar um aplicativo não apaga os dados dele.
- No `/etc/fstab`, o painel só mexe nas linhas que ele criou (marcadas com `x-painel-linux`) e guarda a versão anterior em `/etc/fstab.painel-backup`.

## Onde ficam as coisas

- `/var/lib/painel-linux/apps/NOME/docker-compose.yml`: cada aplicativo, em formato comum do Docker Compose.
- `/srv/painel/NOME`: dados dos aplicativos da loja, se você não escolher outra pasta.
- `/mnt/NOME`: discos e unidades de rede montados pelo painel.
- `/var/lib/painel-linux/backup.json`: a configuração do backup.

## A lista da loja

O painel busca o [`catalog.json`](catalog.json) da branch `main` deste repositório
de hora em hora, quando a loja é aberta, ou pelo botão **Atualizar lista**. Para
incluir um aplicativo, basta acrescentá-lo ali: ele aparece em todos os painéis.
Sem internet, a loja usa a última lista recebida ou a que veio com o painel.
Quem já instalou um aplicativo não é afetado por mudanças na lista.

Quem altera esse arquivo decide o que a loja oferece, e os aplicativos rodam com
acesso ao Docker: revise cada mudança e proteja a conta do GitHub com verificação
em duas etapas.

| Campo | Para que serve |
| --- | --- |
| `id`, `title`, `category`, `desc`, `icon`, `color`, `note` | Como o aplicativo aparece. Os ícones estão em `web/app.js`. |
| `port`, `path` | Porta padrão (0 se não tem tela) e, se precisar, o caminho da página. |
| `yaml` | O docker-compose, com `{{PORT}}`, `{{DATA}}`, `{{MEDIA}}`, `{{TZ}}` e `{{SECRET}}` (senha aleatória). |
| `media` | `true` se usa `{{MEDIA}}`, a pasta dos arquivos do usuário. |
| `fields` | Perguntas extras, como um token. Cada `key` vira `"{{KEY}}"` no `yaml`, sempre entre aspas duplas. |
| `arch` | Processadores com imagem disponível: `amd64`, `arm64`, `arm`. |
| `format` | Só quando o aplicativo exige um painel mais novo (`catalogFormat` em `catalog.go`). |

Para usar outra lista, defina `PAINEL_CATALOG_URL` em `/etc/default/painel-linux`.
O valor `off` desliga a busca. Confira a lista com `go test ./...` antes de publicar.

## Publicar uma versão

O botão de atualizar o painel usa a última *release* do GitHub que não seja rascunho
nem prévia. Crie uma com a etiqueta `vVERSAO` (por exemplo, `v0.6.0`) e anexe os três
arquivos `painel-linux_VERSAO_*.deb` de `dist/`, sem mudar os nomes. O texto da release
aparece no painel em **O que mudou**. Quem pode publicar ali pode instalar programas
em todos os servidores com o painel, então proteja a conta.

## Desenvolver

Precisa de Go 1.25 ou mais novo, sem outras dependências. O terminal usa o
[xterm.js](https://xtermjs.org) (licença MIT), incluído em `web/vendor/`.

```sh
go test ./...
./build.sh        # gera os pacotes em dist/
```

Para testar discos sem risco, use um arquivo como disco virtual e um fstab de teste:

```sh
truncate -s 300M /tmp/disco.img && sudo losetup -fP /tmp/disco.img
sudo PAINEL_ALLOW_LOOP=1 PAINEL_DATA=/tmp/painel PAINEL_FSTAB=/tmp/fstab \
  PAINEL_CONFIG=/tmp/painel.conf PAINEL_ADDR=:8088 go run .
```
