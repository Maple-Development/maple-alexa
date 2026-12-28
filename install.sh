#!/bin/sh
set -eu

REPO=Maple-Development/maple-alexa
LIB=/usr/local/lib/maple-alexa
BIN=/usr/local/bin/maple-alexa
DATA=/var/lib/maple-alexa
SETTINGS=/etc/maple-alexa.env
UNIT=/etc/systemd/system/maple-alexa.service
FFMPEG_URL=https://github.com/eugeneware/ffmpeg-static/releases/download/b6.1.1/ffmpeg-linux
PORT=3100

say() { printf '%s\n' "$*"; }
fail() { printf 'Sorry: %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

remove() {
	systemctl disable --now maple-alexa 2>/dev/null || true
	if have tailscale && tailscale funnel status 2>/dev/null | grep -q "127.0.0.1:$PORT"; then
		tailscale funnel --https=443 off || true
	fi
	rm -rf "$UNIT" "$BIN" "$LIB"
	systemctl daemon-reload
	say "Removed. Your songs and logins are still in $DATA, and your settings in $SETTINGS."
	say "To delete those too: sudo rm -rf $DATA $SETTINGS && sudo userdel maple-alexa"
}

[ "$(id -u)" = 0 ] || fail "run this with sudo."
have systemctl || fail "this needs a system that uses systemd, like Raspberry Pi OS or DietPi."
if [ "${1:-}" = remove ]; then
	remove
	exit
fi

case "$(uname -m)" in
	aarch64 | arm64) ARCH=arm64 FFMPEG_ARCH=arm64 FFMPEG_SUM=6bb182d0d75d23028db82e9e4f723ca69b853d055698486e6984ddb2c06fb8ce ;;
	armv6l | armv7l) ARCH=arm FFMPEG_ARCH=arm FFMPEG_SUM=0afba4a11110e6e402053e0fc14c33a7eb207d7a588688ae87dba471a0f06c71 ;;
	x86_64) ARCH=amd64 FFMPEG_ARCH=x64 FFMPEG_SUM=e7e7fb30477f717e6f55f9180a70386c62677ef8a4d4d1a5d948f4098aa3eb99 ;;
	*) fail "there's no version for $(uname -m)." ;;
esac

TEMP=$(mktemp -d)
trap 'rm -rf "$TEMP"' EXIT
download() { curl -fsSL --retry 3 -o "$2" "$1" || fail "couldn't download $1"; }

if [ -n "${1:-}" ]; then
	[ -f "$1" ] || fail "there's no file at $1."
	cp "$1" "$TEMP/maple-alexa"
else
	say "Downloading Maple for Alexa…"
	RELEASE=https://github.com/$REPO/releases/latest/download
	download "$RELEASE/maple-alexa-linux-$ARCH" "$TEMP/maple-alexa"
	download "$RELEASE/checksums.txt" "$TEMP/checksums.txt"
	WANT=$(awk -v name="maple-alexa-linux-$ARCH" '$2 == name || $2 == "*" name { print $1 }' "$TEMP/checksums.txt")
	[ -n "$WANT" ] && printf '%s  %s\n' "$WANT" "$TEMP/maple-alexa" | sha256sum -c - >/dev/null 2>&1 || fail "the download is damaged, so try again."
fi

mkdir -p "$LIB"
if have ffmpeg; then
	FFMPEG=$(command -v ffmpeg)
else
	FFMPEG=$LIB/ffmpeg
	if ! printf '%s  %s\n' "$FFMPEG_SUM" "$FFMPEG" | sha256sum -c - >/dev/null 2>&1; then
		say "Downloading ffmpeg…"
		download "$FFMPEG_URL-$FFMPEG_ARCH" "$TEMP/ffmpeg"
		printf '%s  %s\n' "$FFMPEG_SUM" "$TEMP/ffmpeg" | sha256sum -c - >/dev/null 2>&1 || fail "the ffmpeg download is damaged, so try again."
		install -m 755 "$TEMP/ffmpeg" "$FFMPEG"
	fi
fi

id maple-alexa >/dev/null 2>&1 || useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin maple-alexa
install -d -o maple-alexa -g maple-alexa -m 700 "$DATA"

if [ ! -f "$SETTINGS" ]; then
	PUBLIC_URL=${PUBLIC_URL:-}
	if [ -z "$PUBLIC_URL" ] && have tailscale; then
		NAME=$(tailscale status --json 2>/dev/null | sed -n 's/.*"DNSName": *"\([^"]*[^".]\)\.\{0,1\}".*/\1/p' | head -n 1)
		if [ -n "$NAME" ]; then
			say "Opening https://$NAME to the internet with Tailscale, so Alexa can reach this…"
			tailscale funnel --bg "$PORT" >/dev/null || fail "Tailscale Funnel isn't turned on. Run 'sudo tailscale funnel $PORT', follow its link, then try again."
			PUBLIC_URL=https://$NAME
		fi
	fi
	if [ -z "$PUBLIC_URL" ]; then
		printf 'Which https address reaches port %s on this device? ' "$PORT"
		read -r PUBLIC_URL </dev/tty
	fi
	MAPLE_TOKEN=${MAPLE_TOKEN:-}
	if [ -z "$MAPLE_TOKEN" ]; then
		say "Make a personal token at https://play.maple.music/developers with listening:write, connect:device, transfer:receive and transfer:automatic."
		printf 'Paste it here (it stays hidden): '
		stty -echo </dev/tty
		read -r MAPLE_TOKEN </dev/tty || true
		stty echo </dev/tty
		printf '\n'
	fi
	case "$MAPLE_TOKEN" in
		maple_*) ;;
		*) fail "that isn't a Maple token. It should start with maple_." ;;
	esac
	(
		umask 077
		printf 'PUBLIC_URL=%s\nMAPLE_TOKEN=%s\nFFMPEG=%s\nMAPLE_DATA=%s\n' "${PUBLIC_URL%/}" "$MAPLE_TOKEN" "$FFMPEG" "$DATA" >"$SETTINGS"
	)
fi

systemctl stop maple-alexa 2>/dev/null || true
install -m 755 "$TEMP/maple-alexa" "$LIB/maple-alexa"
chown -R maple-alexa:maple-alexa "$DATA"

cat >"$BIN" <<EOF
#!/bin/sh
[ "\$(id -u)" = 0 ] || exec sudo "\$0" "\$@"
case "\${1:-}" in
	setup | amazon)
		systemctl stop maple-alexa
		set -a
		. $SETTINGS
		set +a
		runuser -u maple-alexa -- $LIB/maple-alexa "\$@"
		result=\$?
		systemctl start maple-alexa
		exit \$result
		;;
	start | stop | restart | status) exec systemctl "\$1" maple-alexa ;;
	logs) exec journalctl -u maple-alexa -n 100 -f ;;
	*) echo "Use: maple-alexa setup | amazon | start | stop | restart | status | logs" ;;
esac
EOF
chmod 755 "$BIN"

cat >"$UNIT" <<EOF
[Unit]
Description=Maple for Alexa
After=network-online.target tailscaled.service
Wants=network-online.target

[Service]
User=maple-alexa
EnvironmentFile=$SETTINGS
Environment=GOMEMLIMIT=64MiB
ExecStart=$LIB/maple-alexa
Restart=always
RestartSec=5
MemoryMax=200M
CPUWeight=50
StateDirectory=maple-alexa
StateDirectoryMode=0700
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
CapabilityBoundingSet=

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable maple-alexa >/dev/null 2>&1

if [ ! -f "$DATA/skill.json" ] && [ -e /dev/tty ] && [ -z "${SKIP_SETUP:-}" ]; then
	"$BIN" setup </dev/tty
	"$BIN" amazon </dev/tty
fi
systemctl restart maple-alexa
say "Maple for Alexa is running, and starts by itself from now on. See what it's doing with: maple-alexa logs"
