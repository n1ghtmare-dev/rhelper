#!/bin/sh
# RHelper — установка агента на Linux и macOS одной командой:
#
#   curl -fsSL https://relay.example.org/i.sh | sh
#
# Что делает: по /dl/manifest.json скачивает rh-agent для этой системы
# (linux/darwin × amd64/arm64; curl, иначе wget), сверяет sha256 (sha256sum
# или shasum -a 256) и от root (sudo, если нужно; пароль sudo спрашивает
# с терминала, не из канала curl) выполняет «rh-agent pair» — код для
# кабинета появится в терминале — и «rh-agent service-install». Если агент
# уже установлен и привязан (есть конфиг и служба) — только обновляет
# бинарник и перезапускает службу, без нового кода.
#
# RH_RELAY — адрес посредника вместо https://relay.example.org (для проверки).
# RH_INSTALL_NOMAIN=1 — только объявить функции (install_test.sh).
#
# Только POSIX sh (на macOS и в Debian /bin/sh — не bash). Весь код —
# в функциях, main вызывается последней строкой: оборванная загрузка через
# «| sh» не выполнит полскрипта.
#
# Манифест разбирается без jq. Его генерирует наш CI (cmd/rh-manifest, формат
# в internal/release; тесты там же прогоняют этот разбор) в фиксированном виде:
#   {"version":"1.2.3","files":{"linux-amd64":{"url":"/dl/rh-agent-linux-amd64","sha256":"<64 hex>"},...}}
# Допустимы любые пробелы и переводы строк между элементами и любой порядок
# полей; в значениях не должно быть пробелов, кавычек и «}», объекты сборок —
# плоские (только строковые поля). Это верно для версий, путей и sha256.
set -eu

RH_DEFAULT_RELAY=__RH_PUBLIC_URL__

say() { printf '%s\n' "$*"; }
die() {
	printf 'Ошибка установки RHelper: %s\n' "$*" >&2
	exit 1
}

# rh_platform OS ARCH (вывод uname -s, uname -m) → ключ манифеста.
rh_platform() {
	case $1 in
	Linux) rh_os=linux ;;
	Darwin) rh_os=darwin ;;
	*) die "система $1 не поддерживается (нужны Linux или macOS)" ;;
	esac
	case $2 in
	x86_64 | amd64) rh_arch=amd64 ;;
	aarch64 | arm64) rh_arch=arm64 ;;
	*) die "архитектура $2 не поддерживается (нужны x86_64 или arm64)" ;;
	esac
	printf '%s-%s\n' "$rh_os" "$rh_arch"
}

# rh_detect_platform: платформа этой машины. На Mac с Apple Silicon оболочка
# может работать под Rosetta (uname -m = x86_64) — берём родную arm64.
rh_detect_platform() {
	rh_m=$(uname -m)
	if [ "$(uname -s)" = Darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
		rh_m=arm64
	fi
	rh_platform "$(uname -s)" "$rh_m"
}

# rh_manifest_flat JSON: манифест без пробельных символов.
rh_manifest_flat() { printf '%s' "$1" | tr -d ' \t\r\n'; }

rh_manifest_version() {
	rh_manifest_flat "$1" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p'
}

# rh_manifest_field JSON PLATFORM FIELD → значение поля (url, sha256) сборки
# для PLATFORM; пусто, если такой сборки или поля нет.
rh_manifest_field() {
	rh_obj=$(rh_manifest_flat "$1" | sed -n 's/.*"'"$2"'":{\([^}]*\)}.*/\1/p')
	printf '%s' "$rh_obj" | sed -n 's/.*"'"$3"'":"\([^"]*\)".*/\1/p'
}

# rh_abs_url BASE URL → полный адрес файла; файл должен лежать на посреднике.
rh_abs_url() {
	case $2 in
	//*) die "в манифесте плохой url: $2" ;;
	/*) printf '%s%s\n' "$1" "$2" ;;
	"$1"/*) printf '%s\n' "$2" ;;
	*) die "в манифесте плохой url: $2 (файл должен быть на $1)" ;;
	esac
}

# rh_insecure_base BASE: посредник по http:// не на этой машине — бинарник,
# который запустится от root, едет без TLS.
rh_insecure_base() {
	case $1 in
	http://localhost | http://localhost[:/]* | http://127.0.0.1 | http://127.0.0.1[:/]* | http://\[::1\]*) return 1 ;;
	http://*) return 0 ;;
	*) return 1 ;;
	esac
}

# rh_fetch URL OUT (OUT = - для stdout).
rh_fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		die "нужен curl или wget"
	fi
}

# rh_sha256 FILE → sha256 в нижнем регистре.
rh_sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		rh_sum=$(sha256sum "$1")
	elif command -v shasum >/dev/null 2>&1; then
		rh_sum=$(shasum -a 256 "$1")
	else
		die "нужен sha256sum или shasum"
	fi
	printf '%s\n' "${rh_sum%% *}" | tr 'A-F' 'a-f'
}

# rh_root CMD...: выполнить от root (через sudo, если мы не root).
rh_root() {
	if [ "$rh_sudo" = 1 ]; then
		sudo "$@"
	else
		"$@"
	fi
}

main() {
	base=${RH_RELAY:-$RH_DEFAULT_RELAY}
	base=${base%/}
	case "$base" in __*) die "Скопируйте команду подключения из кабинета RHelper (RH_RELAY)" ;; esac
	platform=$(rh_detect_platform)

	if rh_insecure_base "$base"; then
		say "Внимание: посредник $base без https — файлы скачиваются без шифрования и их можно подменить в сети." >&2
	fi

	if [ "$(id -u)" -eq 0 ]; then
		rh_sudo=0
	elif command -v sudo >/dev/null 2>&1; then
		rh_sudo=1
		# Сразу, до скачивания: пароль sudo спрашивает с терминала, не из
		# канала curl.
		say "Нужны права root — sudo может спросить пароль."
		sudo -v || die "не удалось получить права root через sudo (неверный пароль, нет прав sudo или нет терминала). Запустите установку от root."
	else
		die "нужны права root: запустите установку от root (sudo не найден)"
	fi

	say "RHelper: установка с $base ($platform)"
	manifest=$(rh_fetch "$base/dl/manifest.json" -) || die "не удалось скачать $base/dl/manifest.json"
	version=$(rh_manifest_version "$manifest")
	url=$(rh_manifest_field "$manifest" "$platform" url)
	sha=$(rh_manifest_field "$manifest" "$platform" sha256 | tr 'A-F' 'a-f')
	[ -n "$url" ] || die "на посреднике нет сборки RHelper для $platform (версия $version)"
	case $sha in
	*[!0-9a-f]* | '') die "в манифесте плохой sha256 для $platform: $sha" ;;
	esac
	[ ${#sha} -eq 64 ] || die "в манифесте плохой sha256 для $platform: $sha"
	full=$(rh_abs_url "$base" "$url")

	tmp=$(mktemp -d 2>/dev/null || mktemp -d -t rhelper)
	trap 'rm -rf "$tmp"' EXIT
	trap 'rm -rf "$tmp"; exit 130' INT TERM

	say "Версия $version, скачиваю $full ..."
	rh_fetch "$full" "$tmp/rh-agent" || die "не удалось скачать $full"
	got=$(rh_sha256 "$tmp/rh-agent")
	[ "$got" = "$sha" ] || die "контрольная сумма sha256 не совпала (скачано $got, ожидалось $sha) — файл повреждён или подменён"
	chmod 755 "$tmp/rh-agent"

	if [ "${platform%%-*}" = darwin ]; then
		cfg="/Library/Application Support/RHelper/config.json"
		unit=/Library/LaunchDaemons/ru.rhelper.agent.plist
	else
		cfg=/etc/rhelper/config.json
		unit=/etc/systemd/system/rhelper.service
	fi

	# stdin у rh-agent — /dev/null: при «curl | sh» это канал со скриптом.
	if rh_root test -f "$cfg" && [ -f "$unit" ]; then
		say "RHelper уже установлен и привязан — обновляю и перезапускаю службу."
	else
		rh_root "$tmp/rh-agent" pair --relay "$base" </dev/null || die "привязка не завершена"
	fi
	rh_root "$tmp/rh-agent" service-install </dev/null || die "не удалось установить службу"

	say ""
	say "Готово. Устройство «$(uname -n)» подключено."
}

if [ -z "${RH_INSTALL_NOMAIN:-}" ]; then
	main "$@"
fi
