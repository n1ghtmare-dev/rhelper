#!/bin/bash
# Проверка receive.sh без сервера: поддельные systemctl, curl и rh-relay.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

b=$tmp/app
mkdir -p "$b"/{bin,dl,data} "$tmp/fake"
cp "$here/receive.sh" "$b/bin/receive.sh"
echo 'RH_URL=https://relay.example.org' >"$b/deploy.conf"
echo secret >"$b/data/relay.json"

cat >"$tmp/fake/systemctl" <<F
#!/bin/bash
case "\$2" in start) touch "$tmp/up" ;; stop) rm -f "$tmp/up" ;; is-active) [ -f "$tmp/up" ] ;; esac
F
# Посредник «отвечает», если запущен и не помечен сломанным.
cat >"$tmp/fake/curl" <<F
#!/bin/bash
[ -f "$tmp/up" ] || exit 7
grep -q BROKEN "$b/bin/rh-relay" && exit 22
u=\${!#}; p=/\${u#http://*/}
case "\$p" in
/dl/*) cat "$b\$p" ;;
/i) sed 's#__RH_PUBLIC_URL__#https://relay.example.org#' "$b/dl/install.ps1" ;;
/i.sh) sed 's#__RH_PUBLIC_URL__#https://relay.example.org#' "$b/dl/install.sh" ;;
*) echo ok ;;
esac
F
printf '#!/bin/bash\n' >"$tmp/fake/sleep"
chmod +x "$tmp"/fake/*

release() { # release DIR VERSION [comment in the relay]
	rm -rf "$1"; mkdir "$1"
	for a in amd64 arm64; do printf '#!/bin/bash\n# %s\necho %s\n' "${3:-}" "$2" >"$1/rh-relay-linux-$a"; done
	printf '{"version":"%s","files":{}}' "$2" >"$1/manifest.json"
	echo "agent $2" >"$1/rh-agent-linux-amd64"
	echo __RH_PUBLIC_URL__ >"$1/install.ps1"; echo __RH_PUBLIC_URL__ >"$1/install.sh"
	(cd "$1" && sha256sum -- * >"$tmp/sums" && mv "$tmp/sums" SHA256SUMS)
}
deploy() { tar -C "$1" -cf - . | PATH="$tmp/fake:$PATH" SSH_ORIGINAL_COMMAND="$2" bash "$b/bin/receive.sh" >"$tmp/log" 2>&1; }
state() { cat "$b/dl/manifest.json" "$b/dl/rh-agent-linux-amd64"; "$b/bin/rh-relay"; [ -f "$tmp/up" ] && echo up; }
refused() { # refused NAME DIR COMMAND: ничего не меняется
	local before; before=$(state)
	if deploy "$2" "$3"; then fail "$1: принято"; fi
	[ "$(state)" = "$before" ] || { cat "$tmp/log"; fail "$1: состояние изменилось"; }
	[ -z "$(ls -d "$b"/.release.* 2>/dev/null)" ] || fail "$1: остался временный каталог"
	echo "ok   $1"
}

release "$tmp/r1" 1.0.0
cp "$tmp/r1/rh-relay-linux-amd64" "$b/bin/rh-relay"; chmod +x "$b/bin/rh-relay"
cp "$tmp"/r1/{manifest.json,rh-agent-linux-amd64,install.ps1,install.sh} "$b/dl/"
touch "$tmp/up"

release "$tmp/r2" 1.10.0
deploy "$tmp/r2" 'deploy v1.10.0' || { cat "$tmp/log"; fail "обычная выкладка"; }
[ "$("$b/bin/rh-relay")" = 1.10.0 ] && grep -q 1.10.0 "$b/dl/manifest.json" && [ -f "$tmp/up" ] || fail "версия не сменилась"
[ ! -e "$b/dl/rh-relay-linux-amd64" ] || fail "посредник попал в dl"
[ "$(cat "$b"/backups/*/data/relay.json)" = secret ] && [ "$(cat "$b/data/relay.json")" = secret ] || fail "данные"
echo "ok   обычная выкладка"
deploy "$tmp/r2" 'deploy v1.10.0' || fail "повтор той же версии"
echo "ok   повтор той же версии"

release "$tmp/r3" 1.9.0
refused "более старая версия" "$tmp/r3" 'deploy v1.9.0'
release "$tmp/r4" 1.11.0
refused "чужая команда" "$tmp/r4" 'bash -i'
refused "вставка в команду" "$tmp/r4" 'deploy v1.11.0; id'
refused "версия не та" "$tmp/r4" 'deploy v1.12.0'
echo tampered >>"$tmp/r4/rh-agent-linux-amd64"
refused "изменённый файл" "$tmp/r4" 'deploy v1.11.0'
release "$tmp/r4" 1.11.0; echo x >"$tmp/r4/extra"
refused "лишний файл" "$tmp/r4" 'deploy v1.11.0'
release "$tmp/r4" 1.11.0; ln -s /etc/passwd "$tmp/r4/link"
refused "ссылка в архиве" "$tmp/r4" 'deploy v1.11.0'
release "$tmp/r5" 1.12.0 BROKEN
refused "посредник не отвечает: откат" "$tmp/r5" 'deploy v1.12.0'
grep -q 'возвращаю 1.10.0' "$tmp/log" || fail "нет сообщения об откате"

for i in 1 2 3 4 5 6; do release "$tmp/r6" "2.0.$i"; mkdir -p "$b/backups/2026010${i}T000000Z-x"; deploy "$tmp/r6" "deploy v2.0.$i" || fail "2.0.$i"; done
[ "$(ls "$b/backups" | wc -l)" = 5 ] || fail "копий $(ls "$b/backups" | wc -l), а не 5"
echo "ok   хранится пять копий"
echo PASS
