#!/bin/sh
# Проверки функций install.sh без сети и без root:
#   sh install/install_test.sh
# install.sh подключается с RH_INSTALL_NOMAIN=1 — main не запускается.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
RH_INSTALL_NOMAIN=1
# shellcheck source=install/install.sh
. "$here/install.sh"
set +e

failed=0
expect() { # name got want
	if [ "$2" = "$3" ]; then
		echo "ok   $1"
	else
		echo "FAIL $1: получено '$2', ожидалось '$3'"
		failed=$((failed + 1))
	fi
}
expect_fail() { # name command...
	name=$1
	shift
	if ("$@") >/dev/null 2>&1; then
		echo "FAIL $name: ожидалась ошибка"
		failed=$((failed + 1))
	else
		echo "ok   $name"
	fi
}

expect 'Linux x86_64' "$(rh_platform Linux x86_64)" linux-amd64
expect 'Linux amd64' "$(rh_platform Linux amd64)" linux-amd64
expect 'Linux aarch64' "$(rh_platform Linux aarch64)" linux-arm64
expect 'Linux arm64' "$(rh_platform Linux arm64)" linux-arm64
expect 'Darwin x86_64' "$(rh_platform Darwin x86_64)" darwin-amd64
expect 'Darwin arm64' "$(rh_platform Darwin arm64)" darwin-arm64
expect_fail 'Linux i686 не поддерживается' rh_platform Linux i686
expect_fail 'FreeBSD не поддерживается' rh_platform FreeBSD amd64

hash_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
hash_b=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
manifest='{"version":"1.2.3","files":{
  "linux-amd64":{"url":"/dl/rh-agent-linux-amd64","sha256":"'$hash_a'"},
  "linux-arm64": { "url" : "/dl/rh-agent-linux-arm64", "sha256": "'$hash_b'" },
	"darwin-arm64":{"sha256":"'$hash_b'","url":"/dl/rh-agent-darwin-arm64"},
  "windows-amd64":{"url":"/dl/rh-agent-windows-amd64.exe","sha256":"'$hash_a'"}}}'

expect 'манифест: версия' "$(rh_manifest_version "$manifest")" 1.2.3
expect 'манифест: linux-amd64 url' "$(rh_manifest_field "$manifest" linux-amd64 url)" /dl/rh-agent-linux-amd64
expect 'манифест: linux-amd64 sha256' "$(rh_manifest_field "$manifest" linux-amd64 sha256)" "$hash_a"
expect 'манифест: linux-arm64 url (пробелы)' "$(rh_manifest_field "$manifest" linux-arm64 url)" /dl/rh-agent-linux-arm64
expect 'манифест: linux-arm64 sha256' "$(rh_manifest_field "$manifest" linux-arm64 sha256)" "$hash_b"
expect 'манифест: darwin-arm64 url (другой порядок)' "$(rh_manifest_field "$manifest" darwin-arm64 url)" /dl/rh-agent-darwin-arm64
expect 'манифест: darwin-arm64 sha256' "$(rh_manifest_field "$manifest" darwin-arm64 sha256)" "$hash_b"
expect 'манифест: нет darwin-amd64' "$(rh_manifest_field "$manifest" darwin-amd64 url)" ''

expect 'url: относительный' "$(rh_abs_url https://rh.example.ru /dl/x)" https://rh.example.ru/dl/x
expect 'url: тот же сервер' "$(rh_abs_url https://rh.example.ru https://rh.example.ru/dl/x)" https://rh.example.ru/dl/x
expect_fail 'url: чужой сервер' rh_abs_url https://rh.example.ru https://evil.example.com/x
expect_fail 'url: без схемы' rh_abs_url https://rh.example.ru dl/x

insecure() { if rh_insecure_base "$1"; then echo yes; else echo no; fi; }
expect 'http: чужой сервер' "$(insecure http://rh.example.ru)" yes
expect 'http: с портом' "$(insecure http://rh.example.ru:8080/)" yes
expect 'https' "$(insecure https://rh.example.ru)" no
expect 'http: 127.0.0.1' "$(insecure http://127.0.0.1:8790)" no
expect 'http: localhost' "$(insecure http://localhost:8790)" no
expect 'http: localhost.evil.com' "$(insecure http://localhost.evil.com)" yes
expect 'http: 127.evil.com' "$(insecure http://127.evil.com)" yes
expect 'http: [::1]' "$(insecure 'http://[::1]:8790')" no

tmp=$(mktemp -d)
printf abc >"$tmp/f"
expect 'sha256 файла' "$(rh_sha256 "$tmp/f")" ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad
rm -rf "$tmp"

if [ "$failed" -ne 0 ]; then
	echo "FAILED: $failed"
	exit 1
fi
echo PASS
