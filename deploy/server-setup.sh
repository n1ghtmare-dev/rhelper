#!/bin/sh
# RHelper — первая настройка сервера посредника (Ubuntu/Debian, systemd, nginx).
# Запускать от root; повторный запуск безопасен (идемпотентно).
#
#   scp -P 22 deploy/server-setup.sh deploy/rh-relay.service deploy/nginx-rh.conf root@SERVER:/root/rhelper-setup/
#   ssh -p 22 root@SERVER RH_DOMAIN=relay.example.org sh /root/rhelper-setup/server-setup.sh --vhost /etc/nginx/conf.d/relay.example.org.conf --certbot you@example.com
#
# Параметры:
#   --vhost PATH        куда положить nginx-vhost (обязательно; файл, который
#                       nginx подключает внутри http {}: conf.d/, sites-enabled/,
#                       vhosts/… у ISPmanager). Чужой существующий файл не трогаем.
#   --cert PATH --key PATH
#                       готовый сертификат (например, выпущенный ISPmanager).
#                       По умолчанию /etc/letsencrypt/live/relay.example.org/{fullchain,privkey}.pem
#   --certbot EMAIL     если сертификата нет — получить его certbot'ом (webroot);
#                       EMAIL = - — без почты.
#   --listen-ip IP      слушать IP:80/IP:443 (по умолчанию — IP, который уже
#                       указан в listen у других сайтов на :443, если такой есть).
#   --relay-bin PATH    сразу поставить бинарник посредника (иначе его положит CI).
#
# Что делает: пользователь rhelper; /opt/rhelper/{bin,dl} (root, 755) и
# /opt/rhelper/data (rhelper, 700); /etc/systemd/system/rh-relay.service
# (enable + start — когда есть бинарник и relay.json); nginx-vhost — с
# «nginx -t» перед reload и откатом своего файла при ошибке. Существующие
# конфиги сайтов не меняет.
set -eu

DOMAIN=${RH_DOMAIN:-}
case "$DOMAIN" in ''|*[!A-Za-z0-9.-]*) echo "Укажите RH_DOMAIN с именем сервера" >&2; exit 1 ;; esac
BASE=/opt/rhelper
UNIT=/etc/systemd/system/rh-relay.service
ACME_ROOT=/var/www/rhelper-acme
MARK='RHelper relay — nginx-vhost'
LE_CERT=/etc/letsencrypt/live/$DOMAIN/fullchain.pem
LE_KEY=/etc/letsencrypt/live/$DOMAIN/privkey.pem

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '%s\n' "$*"; }
die() {
	printf 'server-setup: %s\n' "$*" >&2
	exit 1
}

vhost= cert= key= certbot_email= listen_ip= relay_bin=
while [ $# -gt 0 ]; do
	case $1 in
	--vhost) vhost=${2:?}; shift 2 ;;
	--cert) cert=${2:?}; shift 2 ;;
	--key) key=${2:?}; shift 2 ;;
	--certbot) certbot_email=${2:?}; shift 2 ;;
	--listen-ip) listen_ip=${2:?}; shift 2 ;;
	--relay-bin) relay_bin=${2:?}; shift 2 ;;
	-h | --help) sed -n '2,25p' "$0"; exit 0 ;;
	*) die "неизвестный параметр $1 (см. --help)" ;;
	esac
done

[ "$(id -u)" -eq 0 ] || die "нужен root"
[ -n "$vhost" ] || die "укажите --vhost PATH (см. --help)"
[ -f "$here/rh-relay.service" ] && [ -f "$here/nginx-rh.conf" ] || die "рядом со скриптом нужны rh-relay.service и nginx-rh.conf"
command -v systemctl >/dev/null || die "нужен systemd"
command -v nginx >/dev/null || die "нужен nginx"
command -v rsync >/dev/null || say "Внимание: нет rsync — CI-деплой им пользуется (apt-get install rsync)."

# --- пользователь и каталоги ---
if ! id rhelper >/dev/null 2>&1; then
	nologin=/usr/sbin/nologin
	[ -x $nologin ] || nologin=/bin/false
	useradd --system --user-group --home-dir "$BASE" --no-create-home --shell "$nologin" rhelper
	say "Создан пользователь rhelper."
fi
install -d -o root -g root -m 755 "$BASE" "$BASE/bin" "$BASE/dl"
install -d -o rhelper -g rhelper -m 700 "$BASE/data"
# Файлы данных (relay.json, devices.json) — только для rhelper.
find "$BASE/data" -mindepth 1 ! -user rhelper -exec chown rhelper:rhelper {} + 2>/dev/null || true

if [ -n "$relay_bin" ]; then
	install -o root -g root -m 755 "$relay_bin" "$BASE/bin/rh-relay.new"
	mv -f "$BASE/bin/rh-relay.new" "$BASE/bin/rh-relay"
	say "Посредник: $("$BASE/bin/rh-relay" version)"
fi

# --- systemd ---
if ! cmp -s "$here/rh-relay.service" "$UNIT"; then
	install -o root -g root -m 644 "$here/rh-relay.service" "$UNIT"
	systemctl daemon-reload
	say "Установлен $UNIT."
fi
have_bin=0 have_cfg=0
[ -x "$BASE/bin/rh-relay" ] && have_bin=1
[ -f "$BASE/data/relay.json" ] && have_cfg=1
# Включаем, только когда есть что запускать (иначе Restart=always крутил бы ошибку).
if [ $have_bin = 1 ] && [ $have_cfg = 1 ]; then
	systemctl enable rh-relay >/dev/null 2>&1 || true
	systemctl restart rh-relay
	sleep 1
	systemctl is-active --quiet rh-relay && say "rh-relay запущен." || say "Внимание: rh-relay не запустился — journalctl -u rh-relay -n 50"
fi

# --- nginx ---
if [ -e "$vhost" ] && ! grep -q "$MARK" "$vhost"; then
	die "$vhost уже существует и это не наш файл — не трогаю. Укажите другой --vhost."
fi
# Повторный запуск без --cert/--key: пути из уже установленного нашего vhost.
if [ -z "$cert" ] && [ -f "$vhost" ]; then
	cert=$(sed -n 's/^[[:space:]]*ssl_certificate[[:space:]]\{1,\}\([^;]*\);.*/\1/p' "$vhost" | head -n 1)
fi
if [ -z "$key" ] && [ -f "$vhost" ]; then
	key=$(sed -n 's/^[[:space:]]*ssl_certificate_key[[:space:]]\{1,\}\([^;]*\);.*/\1/p' "$vhost" | head -n 1)
fi
[ -n "$cert" ] || cert=$LE_CERT
[ -n "$key" ] || key=$LE_KEY
# Домен не должен уже обслуживаться другим конфигом.
if nginx -T 2>/dev/null | grep -v '^#' | grep -q "server_name[^;]*[[:space:]]$DOMAIN[;[:space:]]"; then
	if [ ! -e "$vhost" ]; then
		say "Внимание: server_name $DOMAIN уже встречается в конфигах nginx (nginx -T | grep $DOMAIN) — проверьте, что это не другой сайт."
	fi
fi
if [ -z "$listen_ip" ]; then
	ips=$(nginx -T 2>/dev/null | sed -n 's/^[[:space:]]*listen[[:space:]]\{1,\}\([0-9][0-9.]*\):443[^0-9].*/\1/p' | sort -u)
	listen_ip=$(printf '%s\n' "$ips" | head -n 1)
	if [ "$(printf '%s\n' "$ips" | grep -c .)" -gt 1 ]; then
		say "Внимание: сайты слушают :443 на нескольких IP ($(printf '%s' "$ips" | tr '\n' ' ')) — беру $listen_ip."
		say "  Если relay.example.org резолвится в другой адрес, повторите с --listen-ip IP."
	fi
	[ -n "$listen_ip" ] && say "Сайты слушают $listen_ip:443 — vhost будет слушать тот же адрес."
fi

# render FULL|HTTP → текст vhost в stdout.
render() {
	if [ "$1" = HTTP ]; then
		# Только map и сервер на :80 (до второго «server {»).
		awk '/^server \{/ { n++ } n < 2 { print }' "$here/nginx-rh.conf"
	else
		cat "$here/nginx-rh.conf"
	fi | sed "s/relay[.]example[.]org/$DOMAIN/g" | sed \
		-e "s|$LE_CERT|$cert|" \
		-e "s|$LE_KEY|$key|" \
		-e "s|^\\([[:space:]]*listen\\) 80;|\\1 ${listen_ip:+$listen_ip:}80;|" \
		-e "s|^\\([[:space:]]*listen\\) 443 |\\1 ${listen_ip:+$listen_ip:}443 |"
}

# put_vhost FULL|HTTP: записать vhost, nginx -t, reload; при ошибке — откат.
put_vhost() {
	tmp=$(mktemp)
	render "$1" >"$tmp"
	if [ -f "$vhost" ] && cmp -s "$tmp" "$vhost"; then
		rm -f "$tmp"
		return 0
	fi
	backup=
	if [ -f "$vhost" ]; then
		backup=$(mktemp)
		cp -p "$vhost" "$backup"
	fi
	mkdir -p "$(dirname "$vhost")"
	install -o root -g root -m 644 "$tmp" "$vhost"
	rm -f "$tmp"
	if ! nginx -t; then
		if [ -n "$backup" ]; then mv -f "$backup" "$vhost"; else rm -f "$vhost"; fi
		die "nginx -t не прошёл — свой файл $vhost откатил, nginx не перезагружен"
	fi
	if ! systemctl reload nginx; then
		# Работающий nginx остался на старой конфигурации — вернём и файл.
		if [ -n "$backup" ]; then mv -f "$backup" "$vhost"; else rm -f "$vhost"; fi
		die "nginx -t прошёл, но systemctl reload nginx не удался (nginx не запущен или управляется иначе, например ISPmanager?) — свой файл $vhost откатил. Смотрите: systemctl status nginx; journalctl -u nginx -n 50"
	fi
	[ -n "$backup" ] && rm -f "$backup"
	say "nginx: $vhost ($1) установлен, reload выполнен."
}

mkdir -p "$ACME_ROOT"
chmod 755 "$ACME_ROOT"
if [ ! -f "$cert" ] || [ ! -f "$key" ]; then
	put_vhost HTTP
	if [ -n "$certbot_email" ]; then
		command -v certbot >/dev/null || die "нет certbot (apt-get install certbot) — или выпустите сертификат в ISPmanager и передайте --cert/--key"
		if [ "$certbot_email" = - ]; then
			acct=--register-unsafely-without-email
		else
			acct="-m $certbot_email"
		fi
		# shellcheck disable=SC2086
		certbot certonly --webroot -w "$ACME_ROOT" -d "$DOMAIN" --non-interactive --agree-tos $acct \
			--deploy-hook 'systemctl reload nginx'
		cert=$LE_CERT key=$LE_KEY
	else
		say "Нет сертификата ($cert). Пока поставлен только http-vhost (:80 → https)."
		say "Повторите с --certbot EMAIL или с --cert/--key от ISPmanager."
		exit 0
	fi
fi
put_vhost FULL

cat <<EOF

Готово. Дальше:
  1. Бинарник посредника: тег vX.Y.Z в GitHub (CI положит $BASE/bin/rh-relay и $BASE/dl/*)
     или повторите этот скрипт с --relay-bin.
  2. Токен для основного ПК (создаёт и relay.json):
       sudo -u rhelper $BASE/bin/rh-relay token new --data $BASE/data
  3. systemctl restart rh-relay && systemctl status rh-relay
  4. Проверка: curl -sf https://$DOMAIN/dl/manifest.json
  5. На основном ПК: rh-mcp setup --relay https://$DOMAIN
EOF
