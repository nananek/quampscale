#!/bin/sh
# quampscale の初回起動プロビジョニング (Alpine cloud image 上で root で実行される)。
set -eu

LOG=/var/log/quampscale-provision.log
: > "$LOG"
TTY=/dev/ttyS0
[ -c "$TTY" ] || TTY=/dev/console

log() {
    line="[quampscale] $*"
    printf '%s\n' "$line" >> "$LOG"
    printf '%s\n' "$line" | tr -d '\000-\010\013-\037\177' > "$TTY" 2>/dev/null || true
}

run() {
    desc=$1
    shift
    log "$desc"
    if "$@" >> "$LOG" 2>&1; then
        return 0
    else
        rc=$?
        log "失敗 ($rc): $desc"
        tail -n 30 "$LOG" 2>/dev/null | tr -d '\000-\010\013-\037\177' > "$TTY" 2>/dev/null || true
        exit "$rc"
    fi
}

# serial-getty (cloud-getty が ttyS0 / tty1 に置く getty) を止める。
log "serial getty を無効化する"
rc-service cloud-getty stop >> "$LOG" 2>&1 || true
rc-update del cloud-getty default >> "$LOG" 2>&1 || true
if [ -f /etc/inittab ]; then
    sed -i -E '/^(ttyS0|tty1)::respawn:\/sbin\/getty/d; /^# BEGIN cloud-getty$/d; /^# END cloud-getty$/d' /etc/inittab
    kill -HUP 1 >> "$LOG" 2>&1 || true
fi

# cloud-init は DHCP の完了前に runcmd を始めることがあるので、IPv4 の
# default route が付くまで待ってから apk を叩く (QEMU の slirp でも数秒かかる)。
i=0
while [ "$i" -lt 60 ]; do
    if ip route 2>/dev/null | grep -q '^default '; then
        break
    fi
    sleep 1
    i=$((i + 1))
done
if ! ip route 2>/dev/null | grep -q '^default '; then
    log "IPv4 の default route が付かない"
    exit 1
fi

run "パッケージ一覧を更新" apk update
run "必要パッケージを導入" apk add --no-cache \
    bash ca-certificates curl git nftables nftables-openrc openresolv \
    openssh setpriv socat tailscale tailscale-openrc

# ベースイメージやパッケージに含まれる setuid/setgid バイナリ (doas, mount, su,
# traceroute 等) は euid 0 / egid 0 で動き、agent の skuid 制限を迂回したり
# root 昇格の足がかりになる。この VM の agent には不要なので権限を落とす。
find / -xdev -type f \( -perm -4000 -o -perm -2000 \) \
    -exec chmod u-s,g-s {} \; 2>/dev/null || true

# agent ユーザーの準備
if ! grep -q '^agent:' /etc/passwd; then
    log "agent ユーザーが存在しない"
    exit 1
fi
agent_uid=$(id -u agent)
agent_group=$(id -gn agent)
passwd -u agent >> "$LOG" 2>&1 || true
if [ -f /home/agent/.ssh/authorized_keys ]; then
    chown -R agent:"$agent_group" /home/agent/.ssh >> "$LOG" 2>&1 || true
    chmod 0700 /home/agent/.ssh
    chmod 0600 /home/agent/.ssh/authorized_keys
else
    log "警告: /home/agent/.ssh/authorized_keys が無い"
fi
log "agent ユーザー: uid=$agent_uid group=$agent_group"

install -d -m 0755 /etc/quampscale

# agent 用 seccomp フィルタ。起動時のログインシェルと init_scripts は
# quampscale-agent-shell 経由で bash に入り、no_new_privs とこのフィルタを
# 継承する。AF_VSOCK は nftables で止められないため socket(2) で拒否する。
log "agent 用 seccomp フィルタを設置する"
printf '%s' '@AGENT_SECCOMP_BPF_B64@' | base64 -d > /etc/quampscale/agent-seccomp.bpf
chown root:root /etc/quampscale/agent-seccomp.bpf
chmod 0644 /etc/quampscale/agent-seccomp.bpf

cat > /usr/local/bin/quampscale-agent-shell <<'EOF'
#!/bin/sh
set -eu
exec /bin/setpriv --no-new-privs --seccomp-filter /etc/quampscale/agent-seccomp.bpf -- /bin/bash "$@"
EOF
chmod 0755 /usr/local/bin/quampscale-agent-shell

cat > /etc/motd <<'QUAMPSCALE_MOTD_EOF'
@AGENT_MOTD@
QUAMPSCALE_MOTD_EOF
chown root:root /etc/motd
chmod 0644 /etc/motd

# sshd: agent のみ公開鍵で受け付ける
install -d -m 0755 /etc/ssh/sshd_config.d
cat > /etc/ssh/sshd_config.d/00-quampscale.conf <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
AllowUsers agent
PubkeyAuthentication yes
PermitEmptyPasswords no
PrintMotd yes
AllowTcpForwarding no
AllowAgentForwarding no
AllowStreamLocalForwarding no
PermitTunnel no
X11Forwarding no
EOF
chmod 0644 /etc/ssh/sshd_config.d/00-quampscale.conf
ssh-keygen -A >> "$LOG" 2>&1 || true
if ! sshd -t >> "$LOG" 2>&1; then
    log "sshd の設定検査に失敗"
    tail -n 30 "$LOG" 2>/dev/null | tr -d '\000-\010\013-\037\177' > "$TTY" 2>/dev/null || true
    exit 1
fi
rc-update add sshd default >> "$LOG" 2>&1 || true
rc-service sshd restart >> "$LOG" 2>&1 || rc-service sshd start >> "$LOG" 2>&1 || true

# syslog: /var/log/messages をログストリームでも拾えるようにする
if [ -x /etc/init.d/syslog ]; then
    rc-update add syslog default >> "$LOG" 2>&1 || true
    rc-service syslog start >> "$LOG" 2>&1 || true
fi
if [ -x /etc/init.d/klogd ]; then
    rc-update add klogd default >> "$LOG" 2>&1 || true
    rc-service klogd start >> "$LOG" 2>&1 || true
fi

# nftables: agent の IPv4/IPv6 出力は原則すべて落とす。agent は直接外部や
# tailnet へ出ず、bearer プロキシを設定したときだけ guest loopback の入口を許可する。
# sshd への非 tailscale0 からの接続も落とし、eth0 経由で張られた
# セッションの継承 fd を通信経路に使えないようにする。
PROXY_RULE=""
if [ -s /etc/quampscale/vsock-port ]; then
    # guest loopback の bearer プロキシ入口 (TCP) だけを許可する。
    PROXY_RULE="    meta skuid $agent_uid ip daddr 127.0.0.1 tcp dport 18080 accept"
fi
cat > /etc/quampscale/nftables.nft <<EOF
table inet quampscale {
  chain output {
    type filter hook output priority filter; policy accept;
$PROXY_RULE
    meta skuid $agent_uid counter drop
  }
  chain input {
    type filter hook input priority filter; policy accept;
    iifname != "tailscale0" tcp dport 22 counter drop
  }
}
EOF
chmod 0644 /etc/quampscale/nftables.nft

cat > /etc/init.d/quampscale-firewall <<'EOF'
#!/sbin/openrc-run
description="quampscale agent firewall"

start() {
    ebegin "quampscale firewall を読み込む"
    nft -f /etc/quampscale/nftables.nft
    eend $?
}

stop() {
    ebegin "quampscale firewall を外す"
    nft delete table inet quampscale 2>/dev/null
    eend 0
}
EOF
chmod 0755 /etc/init.d/quampscale-firewall

# ttyS0 にログを流す。serial getty は無効化済みなので ttyS0 は自由に使える。
cat > /usr/local/bin/quampscale-logs <<'EOF'
#!/bin/sh
TTY=/dev/ttyS0
[ -c "$TTY" ] || TTY=/dev/console
for f in /var/log/messages /var/log/cloud-init-output.log /var/log/tailscaled.log /var/log/tailscale-up.log /var/log/quampscale-provision.log; do
    touch "$f" 2>/dev/null || true
done
printf '\n[quampscale] シリアルコンソールへのログ出力を開始した\n' > "$TTY"
# guest のログに含まれる端末制御文字でホスト端末を操作されないよう除去する。
tail -n 0 -F \
    /var/log/messages \
    /var/log/cloud-init-output.log \
    /var/log/tailscaled.log \
    /var/log/tailscale-up.log \
    /var/log/quampscale-provision.log 2>&1 | tr -d '\000-\010\013-\037\177' > "$TTY"
EOF
chmod 0755 /usr/local/bin/quampscale-logs

cat > /etc/init.d/quampscale-logs <<'EOF'
#!/sbin/openrc-run
description="quampscale log stream to serial console"

command="/usr/local/bin/quampscale-logs"
command_background="yes"
pidfile="/run/quampscale-logs.pid"

depend() {
    after syslog
}
EOF
chmod 0755 /etc/init.d/quampscale-logs

# Tailscale: daemon は root で tailscale0 を作り、agent はその外へ出られない。
cat > /usr/local/bin/quampscale-tailscale-up <<'EOF'
#!/bin/bash
set -u
LOG=/var/log/tailscale-up.log
log() { printf '[quampscale] %s\n' "$*" >> "$LOG"; }
for _ in $(seq 1 60); do
    [ -S /run/tailscale/tailscaled.sock ] && break
    sleep 1
done
host="$(hostname -s 2>/dev/null || hostname)"
args=(up "--hostname=$host" --accept-dns=true)
if [ -s /etc/quampscale/tailscale-tags ]; then
    args+=("--advertise-tags=$(cat /etc/quampscale/tailscale-tags)")
fi
if [ -s /etc/quampscale/tailscale-authkey ]; then
    args+=(--auth-key="file:/etc/quampscale/tailscale-authkey")
fi
log "起動: tailscale ${args[*]}"
{
    tailscale "${args[@]}"
} >> "$LOG" 2>&1
rc=$?
if [ "$rc" -eq 0 ]; then
    if [ -f /etc/quampscale/tailscale-authkey ]; then
        rm -f /etc/quampscale/tailscale-authkey
        log "authkey を削除した"
    fi
    log "tailscale up 完了"
else
    log "tailscale up 失敗 (exit $rc)"
fi
exit "$rc"
EOF
chmod 0755 /usr/local/bin/quampscale-tailscale-up

cat > /etc/init.d/quampscale-tailscale-up <<'EOF'
#!/sbin/openrc-run
description="quampscale tailscale up"

command="/usr/local/bin/quampscale-tailscale-up"
command_background="yes"
pidfile="/run/quampscale-tailscale-up.pid"

depend() {
    need net
    after tailscale
    after quampscale-logs
}
EOF
chmod 0755 /etc/init.d/quampscale-tailscale-up

# bearer プロキシ用: guest loopback の HTTP 入口を vsock でホスト側プロキシへ中継する。
cat > /usr/local/bin/quampscale-vsock-bridge <<'EOF'
#!/bin/sh
set -eu
PORT_FILE=/etc/quampscale/vsock-port
[ -s "$PORT_FILE" ] || exit 0
PORT=$(tr -d '\r\n' < "$PORT_FILE")
modprobe vmw_vsock_virtio_transport >/dev/null 2>&1 || true
exec socat TCP4-LISTEN:18080,bind=127.0.0.1,reuseaddr,fork "VSOCK-CONNECT:2:$PORT"
EOF
chmod 0755 /usr/local/bin/quampscale-vsock-bridge

cat > /etc/init.d/quampscale-vsock-bridge <<'EOF'
#!/sbin/openrc-run
description="quampscale bearer proxy vsock bridge"

command="/usr/local/bin/quampscale-vsock-bridge"
command_background="yes"
pidfile="/run/quampscale-vsock-bridge.pid"

depend() {
    after net
}
EOF
chmod 0755 /etc/init.d/quampscale-vsock-bridge

rc-update add tailscale default >> "$LOG" 2>&1 || true
rc-update add quampscale-firewall default >> "$LOG" 2>&1 || true
rc-update add quampscale-logs default >> "$LOG" 2>&1 || true
rc-update add quampscale-tailscale-up default >> "$LOG" 2>&1 || true
if [ -s /etc/quampscale/vsock-port ]; then
    rc-update add quampscale-vsock-bridge default >> "$LOG" 2>&1 || true
fi

# 9p マウントは tailscaled より先に設定する。/var/lib/tailscale をマウントして
# tailscale の state をホストに永続化する構成では、tailscaled 起動時に state が
# 見えている必要があるため。
if [ -x /usr/local/sbin/quampscale-mounts.sh ]; then
    run "9p マウントを設定" /usr/local/sbin/quampscale-mounts.sh
fi

log "tailscaled を起動する"
run "tailscaled を起動" rc-service tailscale restart
# agent には tailscale CLI / LocalAPI を使わせない。root 専用にする。
# localapi の dial / ping は非 root でも呼べ、tailscaled 経由で tailnet へ出られる。
i=0
while [ ! -S /run/tailscale/tailscaled.sock ] && [ "$i" -lt 30 ]; do
    sleep 1
    i=$((i + 1))
done
chmod 0700 /run/tailscale 2>/dev/null || true
chmod 0600 /run/tailscale/tailscaled.sock 2>/dev/null || true
# tailscale0 ができてから firewall を読む
run "firewall を読み込む" rc-service quampscale-firewall restart

if [ -s /etc/quampscale/vsock-port ]; then
    run "vsock ブリッジを起動" rc-service quampscale-vsock-bridge restart
fi

# agent の初期化スクリプト (conf.yml から生成されたもの)。
if [ -x /etc/quampscale/init-agent.sh ]; then
    log "初期化スクリプトを agent として実行する"
    if su -s /usr/local/bin/quampscale-agent-shell -c 'export HOME=/home/agent; cd /home/agent; exec /etc/quampscale/init-agent.sh' agent >> "$LOG" 2>&1; then
        log "初期化スクリプト完了"
    else
        rc=$?
        log "初期化スクリプト失敗 ($rc)"
        tail -n 30 "$LOG" 2>/dev/null | tr -d '\000-\010\013-\037\177' > "$TTY" 2>/dev/null || true
        exit "$rc"
    fi
fi

if rc-service quampscale-logs restart >> "$LOG" 2>&1; then
    sleep 1
    # ここから先はログサービスが /var/log/quampscale-provision.log を ttyS0 へ流す。
    TTY=/dev/null
else
    log "警告: ログ出力サービスを起動できない"
fi
log "tailscale up を開始する (認証 URL はこのログに出る)"
rc-service quampscale-tailscale-up restart >> "$LOG" 2>&1 || true
log "provision 完了"
