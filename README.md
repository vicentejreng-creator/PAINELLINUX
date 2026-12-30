# Painel Linux

Painel web para gerenciar Docker e discos em servidores Debian e derivados
(Ubuntu, Linux Mint, Raspberry Pi OS, LMDE e outros). É um único programa, sem
banco de dados, para processadores amd64, arm64 e armhf.

## O que faz

- **Início:** aplicativos instalados, processador, memória, rede e espaço livre.
- **Loja:** 12 aplicativos prontos (Jellyfin, Nextcloud, File Browser, Home Assistant e outros) ou o seu próprio `docker-compose.yml`.
- **Docker:** ligar, parar, reiniciar, remover e ver logs de qualquer container do servidor, além de imagens e volumes.
- **Arquivos:** navegar, enviar (arrastando ou por botão), baixar, editar textos, copiar, mover, renomear, excluir, mudar permissões e abrir fotos, vídeos, músicas e PDF. Cada pessoa vê e altera só o que o usuário Linux dela pode; quem tem sudo pode ligar o modo administrador.
- **Discos:** montar, desmontar, formatar (ext4, exFAT, NTFS), ejetar USB, montar ao ligar e ver a saúde (SMART).

## Instalar

Copie o arquivo `painel-linux-VERSAO.tar.gz` para o servidor e execute:

```sh
tar xzf painel-linux-*.tar.gz
cd painel-linux-*/
sudo ./install.sh
```

O instalador mantém o Docker que já existir; se não houver, instala. No final
ele mostra o endereço (porta 8088) e o código do primeiro acesso.

Para atualizar, repita os passos com a versão nova. Para remover:
`sudo apt remove painel-linux`. Aplicativos e dados continuam no servidor.

## Comandos úteis

| Para | Comando |
| --- | --- |
| Ver o código do primeiro acesso | `sudo painel-linux codigo` |
| Esqueci a senha | `sudo painel-linux redefinir-senha` |
| Ver o registro do painel | `sudo journalctl -u painel-linux` |
| Mudar a porta ou ativar HTTPS | editar `/etc/default/painel-linux` |

## Segurança

- O painel roda como root, porque monta discos e controla o Docker. **Use só na rede local ou por VPN e não abra a porta 8088 na internet.** Sem certificado configurado, a senha trafega sem criptografia na rede.
- Discos do sistema, com swap, com os dados do Docker ou em LVM, RAID ou ZFS não podem ser formatados.
- Formatar exige digitar o nome do disco. O painel recusa se o disco tiver mudado desde que a tela abriu ou se algum container o estiver usando.
- Desinstalar um aplicativo não apaga os dados dele.
- No `/etc/fstab`, o painel só mexe nas linhas que ele criou (marcadas com `x-painel-linux`) e guarda a versão anterior em `/etc/fstab.painel-backup`.

## Onde ficam as coisas

- `/var/lib/painel-linux/apps/NOME/docker-compose.yml`: cada aplicativo, em formato comum do Docker Compose.
- `/srv/painel/NOME`: dados dos aplicativos da loja, se você não escolher outra pasta.
- `/mnt/NOME`: discos montados pelo painel.

## Desenvolver

Precisa de Go 1.24 ou mais novo, sem outras dependências.

```sh
go test ./...
./build.sh        # gera os pacotes em dist/
```

Para testar discos sem risco, use um arquivo como disco virtual e um fstab de teste:

```sh
truncate -s 300M /tmp/disco.img && sudo losetup -fP /tmp/disco.img
sudo PAINEL_ALLOW_LOOP=1 PAINEL_DATA=/tmp/painel PAINEL_FSTAB=/tmp/fstab go run .
```
