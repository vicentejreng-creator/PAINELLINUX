#!/bin/bash
# Gera os pacotes .deb e o arquivo de instalação em dist/.
set -euo pipefail
cd "$(dirname "$0")"
VERSION=${1:-$(cat VERSION)}
rm -rf dist
OUT=dist/painel-linux-$VERSION
mkdir -p "$OUT"
for arch in amd64 arm64 armhf; do
	goarch=${arch/armhf/arm}
	root=$(mktemp -d)
	chmod 755 "$root"
	install -d "$root/DEBIAN" "$root/etc/default" "$root/usr/bin" "$root/lib/systemd/system"
	CGO_ENABLED=0 GOOS=linux GOARCH=$goarch GOARM=6 go build -trimpath \
		-ldflags "-s -w -X main.version=$VERSION" -o "$root/usr/bin/painel-linux" .
	install -m 644 packaging/painel-linux.service "$root/lib/systemd/system/"
	install -m 644 packaging/default "$root/etc/default/painel-linux"
	install -m 755 packaging/postinst packaging/prerm packaging/postrm "$root/DEBIAN/"
	echo /etc/default/painel-linux >"$root/DEBIAN/conffiles"
	cat >"$root/DEBIAN/control" <<EOF
Package: painel-linux
Version: $VERSION
Architecture: $arch
Maintainer: Painel Linux <painel-linux@localhost>
Section: admin
Priority: optional
Depends: util-linux, mount, libc-bin, libpam-modules-bin, e2fsprogs, parted
Recommends: sudo, libpam-systemd, exfatprogs, ntfs-3g, smartmontools, udisks2
Suggests: docker-ce | docker.io
Description: Painel web para gerenciar Docker e discos
 Instala e controla aplicativos Docker e gerencia discos internos e externos
 pelo navegador, em Debian e derivados.
EOF
	dpkg-deb --root-owner-group -Zxz -b "$root" "$OUT/painel-linux_${VERSION}_$arch.deb" >/dev/null
	rm -rf "$root"
done
install -m 755 install.sh "$OUT/"
install -m 644 README.md "$OUT/LEIA-ME.md"
tar -C dist --owner=0 --group=0 -czf "dist/painel-linux-$VERSION.tar.gz" "painel-linux-$VERSION"
ls -lh dist "$OUT"
