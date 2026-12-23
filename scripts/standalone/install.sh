#!/bin/sh
# From a release directory: ./install.sh [--workspace /absolute/path]
# To use an existing deployment, run ./oic connect <url> separately.
set -eu
umask 077
bin=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
state=${OI_STATE:-"$bin/state"}
mode=${1:-install}
port=${OI_PORT:-25100}
case "$port" in *[!0-9]*|'') echo 'invalid OI_PORT' >&2; exit 1;; esac
[ "$port" -ge 1 ] && [ "$port" -le 65535 ] || exit 1
ois="$state/ois"
oic="$state/oic"
conf_s="$ois/ois.yaml"
conf_c="$oic/oic.yaml"
secret() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }
prepare() {
    mkdir -p "$ois" "$oic"
    if [ -f "$conf_s" ] || [ -f "$conf_c" ]; then
        for path in "$conf_s" "$conf_c" "$ois/admin.key" "$ois/channel.key" "$oic/channel.key"; do
            [ -s "$path" ] || { echo "Incomplete existing deployment, missing $path" >&2; exit 1; }
        done
        return
    fi
    listen="127.0.0.1:$port"
    endpoint="http://127.0.0.1:$port"
    if [ "$mode" = prepare ]; then
        listen=":25100"
        endpoint=http://ois:25100
    fi
    [ -s "$ois/admin.key" ] || secret > "$ois/admin.key"
    [ -s "$ois/channel.key" ] || secret > "$ois/channel.key"
    cp "$ois/channel.key" "$oic/channel.key"
    sed -e "s/@PORT@/$port/g" -e "s/@LISTEN@/$listen/g" "$bin/server.yaml.in" > "$conf_s"
    if [ "$mode" = prepare ] || [ -n "${OI_REDIS_URL:-}" ]; then
        echo 'core: {realm: local, endpoint: ois, redis_url_env: OI_REDIS_URL}' >> "$conf_s"
    fi
    sed -e "s|@ENDPOINT@|$endpoint|g" "$bin/host.yaml.in" > "$conf_c"
    if [ "$mode" = prepare ]; then
        chown 1000:1000 "$ois" "$oic" "$conf_s" "$conf_c" "$ois/admin.key" "$ois/channel.key" "$oic/channel.key"
        chmod 700 "$ois" "$oic"
    fi
}
serve() {
    OI_ADMIN_TOKEN=$(cat "$ois/admin.key")
    OI_LOCAL_CHANNEL_TOKEN=$(cat "$ois/channel.key")
    export OI_ADMIN_TOKEN OI_LOCAL_CHANNEL_TOKEN
    if [ "$mode" = serve-ois ]; then
        exec "$bin/ois" --config "$conf_s" start --foreground
    fi
    "$bin/ois" --config "$conf_s" start
    unset OI_ADMIN_TOKEN OI_LOCAL_CHANNEL_TOKEN OI_REDIS_URL
}
case "$mode" in
    prepare) prepare; exit;;
    serve-ois) serve;;
    serve-oic) exec "$bin/oic" --config "$conf_c" start --foreground;;
    --workspace) [ "$#" -eq 2 ] && [ -n "$2" ] || exit 1;;
    install) ;;
    *) echo 'Usage: install.sh [--workspace DIR]' >&2; exit 1;;
esac
prepare
serve
"$bin/oic" --config "$conf_c" start
if [ "$mode" = --workspace ] && [ ! -e "$oic/workspace-installed" ]; then
    "$bin/oic" --config "$conf_c" install "$bin/workspace-bundle/bundle.yaml" --set "root=$2" --set name=local --set apps=filesystem,shell,skills
    touch "$oic/workspace-installed"
fi
echo "OIS admin credential file: $ois/admin.key"
echo "OIC config: $conf_c"
