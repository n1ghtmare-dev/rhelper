#!/bin/bash
# Приём релиза на сервере: ставит посредник и файлы /dl одной версии.
#
# Запускается по SSH отдельным ключом, который умеет только это. Строка в
# ~/.ssh/authorized_keys пользователя, от которого работает посредник:
#   restrict,command="/путь/rhelper/bin/receive.sh" ssh-ed25519 AAAA... rhelper-release
# CI: tar -C dist -cf - . | ssh ... "deploy v1.2.3"
#
# Каталог установки — родитель каталога скрипта: bin/rh-relay, dl/, data/.
# Настройки — deploy.conf в нём же (он не приходит с релизом):
#   RH_URL=https://relay.example.org   публичный адрес
#   RH_LOCAL=http://127.0.0.1:8790     адрес посредника на этой машине
#   RH_UNIT=rh-relay.service           служба systemd --user
#
# Порядок: проверка файлов → копия → остановка → замена → запуск → проверка.
# Любая ошибка после остановки возвращает прежние файлы и запускает их.
# Манифест меняется вместе с посредником: агенты, переподключаясь после его
# перезапуска, сразу видят новую версию.
set -Eeuo pipefail
umask 022

die() { echo "receive: $*" >&2; exit 1; }

base=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
RH_URL='' RH_LOCAL=http://127.0.0.1:8790 RH_UNIT=rh-relay.service
[ -f "$base/deploy.conf" ] || die "нет $base/deploy.conf"
# shellcheck source=/dev/null
. "$base/deploy.conf"
host=${RH_URL#https://}
[ -n "$RH_URL" ] && [ "$host" != "$RH_URL" ] || die "RH_URL в deploy.conf должен начинаться с https://"

[[ ${SSH_ORIGINAL_COMMAND:-} =~ ^deploy\ v((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))$ ]] || die "ожидается команда: deploy vX.Y.Z"
want=${BASH_REMATCH[1]}

export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
ctl() { systemctl --user "$@" "$RH_UNIT"; }
get() { curl -fsS -m 20 -H "Host: $host" "$RH_LOCAL$1"; }
version_of() { grep -oE '"version": *"[^"]*"' "$1" | head -1 | cut -d'"' -f4; }

exec 9>"$base/.deploy.lock"
flock -w 300 9 || die "уже идёт другая выкладка"

# Файлы релиза. Временный каталог рядом: замена — переименование.
stage=$(mktemp -d "$base/.release.XXXXXX")
trap 'rm -rf "$stage"' EXIT
head -c 400000000 | tar -C "$stage" --no-same-owner --no-same-permissions -xf - || die "архив не распаковался"
[ -z "$(find "$stage" -mindepth 1 ! -type f ! -path "$stage/." -print -quit)" ] || die "в архиве есть не только обычные файлы"

case $(uname -m) in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; *) die "архитектура $(uname -m)" ;; esac
relay=rh-relay-linux-$arch
for f in SHA256SUMS manifest.json install.ps1 install.sh "$relay"; do [ -f "$stage/$f" ] || die "в релизе нет $f"; done
(cd "$stage" && sha256sum -c --quiet --strict SHA256SUMS) || die "контрольные суммы не сошлись"
diff <(cd "$stage" && ls -A | grep -vx SHA256SUMS | LC_ALL=C sort) <(awk '{print $2}' "$stage/SHA256SUMS" | LC_ALL=C sort) >&2 || die "состав файлов не совпадает с SHA256SUMS"
chmod 755 "$stage/$relay"
[ "$("$stage/$relay" version)" = "$want" ] || die "версия rh-relay не $want"
[ "$(version_of "$stage/manifest.json")" = "$want" ] || die "версия manifest.json не $want"
old=$(version_of "$base/dl/manifest.json" 2>/dev/null || true)
if [ -n "$old" ] && [ "$old" != "$want" ] && [ "$(printf '%s\n%s\n' "$old" "$want" | sort -V | tail -1)" != "$want" ]; then
	die "на сервере версия $old новее, чем $want"
fi

# Новый каталог dl целиком.
new=$stage/dl
mkdir "$new"
for f in "$stage"/*; do
	n=${f##*/}
	case $n in dl | rh-relay-*) continue ;; esac
	mv "$f" "$new/$n"
done
chmod 644 "$new"/*

# Копия: прежние dl и посредник, данные — при остановленной службе.
mkdir -p -m 700 "$base/backups"
backup=$(mktemp -d "$base/backups/$(date -u +%Y%m%dT%H%M%SZ)-${old:-none}.XXXXXX")

rollback() {
	trap - ERR
	echo "receive: ошибка, возвращаю ${old:-прежнюю версию}" >&2
	ctl stop || true
	if [ -d "$backup/dl" ]; then rm -rf "$base/dl"; mv "$backup/dl" "$base/dl"; fi
	if [ -f "$backup/rh-relay" ]; then mv -f "$backup/rh-relay" "$base/bin/rh-relay"; fi
	ctl start || true
	echo "receive: копия данных до обновления: $backup/data" >&2
	exit 1
}
trap rollback ERR
ctl stop
cp -a "$base/data" "$backup/data"
mv "$base/dl" "$backup/dl"
mv "$new" "$base/dl"
mv "$base/bin/rh-relay" "$backup/rh-relay"
mv "$stage/$relay" "$base/bin/rh-relay"
ctl start

ok=
for _ in $(seq 20); do
	if get / >/dev/null 2>&1; then ok=1; break; fi
	sleep 0.5
done
[ -n "$ok" ]
sleep 2
ctl is-active --quiet
get /dl/manifest.json | cmp -s - "$base/dl/manifest.json"
get /i >"$stage/i"
get /i.sh >"$stage/i.sh"
grep -qF "$RH_URL" "$stage/i"
grep -qF "$RH_URL" "$stage/i.sh"
trap - ERR

# Храним пять последних копий.
ls -1d "$base"/backups/[0-9]*T[0-9]*Z-* | sort -r | tail -n +6 | while read -r d; do rm -rf "$d"; done
echo "receive: установлена версия $want (была ${old:-нет}), копия $backup"
