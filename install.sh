#!/bin/bash
# Instala o Painel Linux em Debian, Ubuntu e derivados.
set -euo pipefail
cd "$(dirname "$0")"

say() { printf '\n\033[1m%s\033[0m\n' "$*"; }
die() { printf '\nErro: %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "execute com sudo: sudo ./install.sh"
command -v apt-get >/dev/null || die "este instalador precisa de um sistema baseado no Debian (apt)."
ARCH=$(dpkg --print-architecture)
DEB=$(find . -maxdepth 1 -name "painel-linux_*_$ARCH.deb" | sort -V | tail -n1)
[ -n "$DEB" ] || die "não há pacote para o processador $ARCH nesta pasta. Se você clonou o código, gere com ./build.sh."
export DEBIAN_FRONTEND=noninteractive

# Descobre qual repositório oficial do Docker serve para esta distribuição.
# Derivados (Mint, Zorin, Pop!_OS, LMDE...) informam a base no os-release.
docker_repo() {
	local ID="" VERSION_CODENAME="" UBUNTU_CODENAME="" DEBIAN_CODENAME=""
	# shellcheck disable=SC1091
	. /etc/os-release
	if [ "$ID" = raspbian ]; then echo "raspbian $VERSION_CODENAME"
	elif [ -n "$UBUNTU_CODENAME" ]; then echo "ubuntu $UBUNTU_CODENAME"
	elif [ -n "$DEBIAN_CODENAME" ]; then echo "debian $DEBIAN_CODENAME"
	elif [ "$ID" = debian ] && [ -n "$VERSION_CODENAME" ]; then echo "debian $VERSION_CODENAME"
	else
		case "$(cut -d. -f1 /etc/debian_version 2>/dev/null)" in
		11*) echo "debian bullseye" ;;
		12*) echo "debian bookworm" ;;
		*) echo "debian trixie" ;;
		esac
	fi
}

install_docker() {
	local distro codename url
	read -r distro codename <<<"$(docker_repo)"
	url=https://download.docker.com/linux/$distro
	apt-get install -y ca-certificates curl
	if curl -fsSLo /dev/null "$url/dists/$codename/Release"; then
		install -m 0755 -d /etc/apt/keyrings
		curl -fsSL "$url/gpg" -o /etc/apt/keyrings/docker.asc
		chmod a+r /etc/apt/keyrings/docker.asc
		echo "deb [arch=$ARCH signed-by=/etc/apt/keyrings/docker.asc] $url $codename stable" >/etc/apt/sources.list.d/docker.list
		if apt-get update && apt-get install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin; then
			return
		fi
		rm -f /etc/apt/sources.list.d/docker.list
		apt-get update
	fi
	say "O repositório oficial do Docker não atende este sistema. Usando o da distribuição."
	apt-get install -y docker.io
}

say "Atualizando a lista de pacotes"
apt-get update

if command -v docker >/dev/null; then
	say "Docker já instalado, vou manter o que existe"
else
	say "Instalando o Docker"
	install_docker
fi
if ! docker compose version >/dev/null 2>&1; then
	say "Instalando o Docker Compose"
	for p in docker-compose-plugin docker-compose-v2 docker-compose; do
		if apt-get install -y "$p" && docker compose version >/dev/null 2>&1; then break; fi
	done
fi
docker compose version >/dev/null 2>&1 ||
	echo "Aviso: não encontrei o Docker Compose v2. O painel abre, mas não instala aplicativos."

say "Instalando o painel"
apt-get install -y "$DEB"
# O serviço do painel pode ter iniciado antes; garante que está de pé.
if [ -d /run/systemd/system ]; then
	sleep 2
	systemctl is-active --quiet painel-linux || die "o serviço não iniciou. Veja: sudo journalctl -u painel-linux"
fi

PORT=$(painel-linux porta) || PORT=80
IP=$(hostname -I 2>/dev/null | awk '{print $1}')
say "Pronto! Abra no navegador: http://${IP:-IP-DO-SERVIDOR}$([ "$PORT" = 80 ] || echo ":$PORT")"
[ "$PORT" = 80 ] || echo "Para mudar a porta, entre no painel e abra Ajustes."
echo "Entre com o mesmo usuário e senha que você usa neste servidor."
