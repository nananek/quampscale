package provision

import (
	"encoding/base64"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/nananek/quampscale/internal/config"
)

type cloudConfig struct {
	Hostname    string     `yaml:"hostname"`
	SSHPwAuth   *bool      `yaml:"ssh_pwauth"`
	DisableRoot bool       `yaml:"disable_root"`
	Bootcmd     [][]string `yaml:"bootcmd"`
	Users       []struct {
		Name              string   `yaml:"name"`
		Shell             string   `yaml:"shell"`
		SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys"`
	} `yaml:"users"`
	WriteFiles []struct {
		Path        string `yaml:"path"`
		Permissions string `yaml:"permissions"`
		Content     string `yaml:"content"`
	} `yaml:"write_files"`
	Runcmd [][]string `yaml:"runcmd"`
}

func TestRenderUserData(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
		TSAuthKey:           "tskey-auth-abc",
		CPUs:                2, MemoryMiB: 2048, DiskGiB: 10,
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("生成した user-data が YAML として読めない: %v\n%s", err, got)
	}
	if cc.Hostname != "camp" {
		t.Fatalf("hostname = %q", cc.Hostname)
	}
	if cc.SSHPwAuth == nil || *cc.SSHPwAuth || !cc.DisableRoot {
		t.Fatalf("ssh 設定が期待と違う: %+v", cc)
	}
	if len(cc.Bootcmd) != 1 || len(cc.Bootcmd[0]) != 3 || !strings.Contains(cc.Bootcmd[0][2], "alpine") {
		t.Fatalf("alpine ユーザー削除の bootcmd が無い: %+v", cc.Bootcmd)
	}
	if len(cc.Users) != 1 || cc.Users[0].Name != "agent" || cc.Users[0].Shell != "/usr/local/bin/quampscale-agent-shell" {
		t.Fatalf("users が期待と違う: %+v", cc.Users)
	}
	if len(cc.Users[0].SSHAuthorizedKeys) != 1 || cc.Users[0].SSHAuthorizedKeys[0] != cfg.AgentAuthorizedKeys[0] {
		t.Fatalf("公開鍵が違う: %+v", cc.Users[0].SSHAuthorizedKeys)
	}
	if len(cc.WriteFiles) != 2 {
		t.Fatalf("write_files の数 = %d", len(cc.WriteFiles))
	}
	if cc.WriteFiles[0].Path != "/usr/local/sbin/quampscale-provision.sh" {
		t.Fatalf("provision スクリプトのパスが違う: %q", cc.WriteFiles[0].Path)
	}
	if !strings.Contains(cc.WriteFiles[0].Content, "tail -n 0 -F") || !strings.Contains(cc.WriteFiles[0].Content, "iifname != \"tailscale0\"") {
		t.Fatalf("provision スクリプトの中身が欠けている")
	}
	if cc.WriteFiles[1].Path != "/etc/quampscale/tailscale-authkey" || cc.WriteFiles[1].Content != "tskey-auth-abc" {
		t.Fatalf("authkey の write_files が期待と違う: %+v", cc.WriteFiles[1])
	}
	if len(cc.Bootcmd) != 1 || len(cc.Bootcmd[0]) != 3 || !strings.Contains(cc.Bootcmd[0][2], "alpine") {
		t.Fatalf("alpine ユーザー削除の bootcmd が無い: %+v", cc.Bootcmd)
	}
	if len(cc.Runcmd) != 1 || len(cc.Runcmd[0]) != 2 || cc.Runcmd[0][0] != "sh" {
		t.Fatalf("runcmd が期待と違う: %+v", cc.Runcmd)
	}
}

func TestRenderUserDataTSTags(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
		TSTags:              []string{"tag:example", "tag:camp-1"},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	found := false
	for _, f := range cc.WriteFiles {
		if f.Path == "/etc/quampscale/tailscale-tags" {
			found = true
			if f.Content != "tag:example,tag:camp-1" {
				t.Fatalf("tailscale-tags = %q", f.Content)
			}
		}
		if f.Path == "/usr/local/sbin/quampscale-provision.sh" && !strings.Contains(f.Content, `--advertise-tags=$(cat /etc/quampscale/tailscale-tags)`) {
			t.Fatalf("tailscale up に advertise-tags の受け渡しが無い")
		}
	}
	if !found {
		t.Fatalf("tailscale-tags の write_files が無い")
	}
}

func TestRenderUserDataWithoutAuthKey(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	if len(cc.WriteFiles) != 1 {
		t.Fatalf("authkey 未設定なのに write_files が %d 個ある", len(cc.WriteFiles))
	}
}

func TestRenderUserDataMountsAndInitScripts(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
		Mounts: []config.Mount{
			{Source: "/srv/quampscale/share", Target: "/home/agent/share"},
			{Source: "/srv/quampscale/ro", Target: "/home/agent/ro", ReadOnly: true},
		},
		InitScripts: []string{
			"cat > \"$HOME/README.md\" <<'EOF'\n# camp\nEOF",
			"echo second",
		},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v\n%s", err, got)
	}
	if len(cc.WriteFiles) != 3 {
		t.Fatalf("write_files の数 = %d", len(cc.WriteFiles))
	}
	mount := cc.WriteFiles[1]
	if mount.Path != "/usr/local/sbin/quampscale-mounts.sh" {
		t.Fatalf("mounts のパス = %q", mount.Path)
	}
	for _, want := range []string{
		"mount -t 9p -o 'trans=virtio,version=9p2000.L,msize=1048576' 'quampscale0' '/home/agent/share'",
		"mount -t 9p -o 'trans=virtio,version=9p2000.L,msize=1048576,ro' 'quampscale1' '/home/agent/ro'",
	} {
		if !strings.Contains(mount.Content, want) {
			t.Errorf("mount script に無い: %q\n%s", want, mount.Content)
		}
	}
	init := cc.WriteFiles[2]
	if init.Path != "/etc/quampscale/init-agent.sh" {
		t.Fatalf("init のパス = %q", init.Path)
	}
	if !strings.Contains(init.Content, "set -euo pipefail") || !strings.Contains(init.Content, "# --- init_scripts[1] ---") || !strings.Contains(init.Content, "echo second") {
		t.Fatalf("init script の中身が違う:\n%s", init.Content)
	}
	provision := cc.WriteFiles[0].Content
	mountAt := strings.Index(provision, "quampscale-mounts.sh")
	tailscaleAt := strings.Index(provision, "rc-service tailscale restart")
	if mountAt < 0 || tailscaleAt < 0 || mountAt > tailscaleAt {
		t.Fatalf("9p マウントが tailscaled 起動より後に置かれている")
	}
}

func TestRenderUserDataBearerProxy(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
		BearerProxies: []config.BearerProxy{
			{Name: "example", Target: "https://api.example.com", Bearer: "host-only-secret"},
		},
	}
	got, err := RenderUserDataWithOptions(cfg, UserDataOptions{BearerProxyPort: 34567})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "host-only-secret") {
		t.Fatal("bearer の実値が user-data に含まれている")
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v\n%s", err, got)
	}
	foundPort := false
	for _, f := range cc.WriteFiles {
		if f.Path == "/etc/quampscale/vsock-port" {
			foundPort = true
			if f.Content != "34567" {
				t.Fatalf("vsock-port = %q", f.Content)
			}
		}
		if f.Path == "/usr/local/sbin/quampscale-provision.sh" {
			for _, want := range []string{
				"socat TCP4-LISTEN:18080,bind=127.0.0.1,reuseaddr,fork",
				"quampscale-vsock-bridge",
				"meta skuid $agent_uid ip daddr 127.0.0.1 tcp dport 18080 accept",
			} {
				if !strings.Contains(f.Content, want) {
					t.Errorf("provision script に無い: %q", want)
				}
			}
		}
	}
	if !foundPort {
		t.Fatal("vsock-port の write_files が無い")
	}

	plain, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(plain), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	for _, f := range cc.WriteFiles {
		if f.Path == "/etc/quampscale/vsock-port" {
			t.Fatal("プロキシ未設定なのに vsock-port が書かれる")
		}
	}
}

func TestProvisionLocksTailscaleSocket(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	var prov string
	for _, f := range cc.WriteFiles {
		if f.Path == "/usr/local/sbin/quampscale-provision.sh" {
			prov = f.Content
		}
	}
	for _, want := range []string{
		"chmod 0700 /run/tailscale",
		"chmod 0600 /run/tailscale/tailscaled.sock",
	} {
		if !strings.Contains(prov, want) {
			t.Errorf("provision script に無い: %q", want)
		}
	}
}

func TestProvisionScriptLocksDownAgentEgress(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	var prov string
	for _, f := range cc.WriteFiles {
		if f.Path == "/usr/local/sbin/quampscale-provision.sh" {
			prov = f.Content
		}
	}
	if prov == "" {
		t.Fatal("provision script が無い")
	}
	if !strings.Contains(prov, "meta skuid $agent_uid counter drop") {
		t.Fatal("agent 出力の drop ルールが無い")
	}
	if strings.Contains(prov, `oifname "tailscale0" ip daddr`) || strings.Contains(prov, `oifname "tailscale0" ip6 daddr`) {
		t.Fatal("agent の tailnet 出力許可が残っている")
	}
}

func TestProvisionAppliesAgentSeccomp(t *testing.T) {
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	if cc.Users[0].Shell != "/usr/local/bin/quampscale-agent-shell" {
		t.Fatalf("agent のシェル = %q", cc.Users[0].Shell)
	}
	var prov string
	for _, f := range cc.WriteFiles {
		if f.Path == "/usr/local/sbin/quampscale-provision.sh" {
			prov = f.Content
		}
	}
	if prov == "" {
		t.Fatal("provision script が無い")
	}
	if strings.Contains(prov, "@AGENT_SECCOMP_BPF_B64@") {
		t.Fatal("seccomp フィルタのプレースホルダが残っている")
	}
	b64 := base64.StdEncoding.EncodeToString(agentSeccompFilter())
	for _, want := range []string{
		"setpriv",
		"printf '%s' '" + b64 + "' | base64 -d > /etc/quampscale/agent-seccomp.bpf",
		"chmod 0644 /etc/quampscale/agent-seccomp.bpf",
		"/bin/setpriv --no-new-privs --seccomp-filter /etc/quampscale/agent-seccomp.bpf -- /bin/bash \"$@\"",
		"su -s /usr/local/bin/quampscale-agent-shell -c",
	} {
		if !strings.Contains(prov, want) {
			t.Errorf("provision script に無い: %q", want)
		}
	}
}

func TestRenderUserDataMotd(t *testing.T) {
	if got, want := formatMotd("abc123def456"), "quampscale abc123def456\nhttps://github.com/nananek/quampscale"; got != want {
		t.Fatalf("formatMotd = %q (want %q)", got, want)
	}
	cfg := &config.Config{
		Hostname:            "camp",
		AgentAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"},
		BearerProxies: []config.BearerProxy{
			{Name: "example", Target: "https://api.example.com", Bearer: "secret"},
		},
	}
	got, err := RenderUserData(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(got), &cc); err != nil {
		t.Fatalf("YAML として読めない: %v", err)
	}
	var prov string
	for _, f := range cc.WriteFiles {
		if f.Path == "/usr/local/sbin/quampscale-provision.sh" {
			prov = f.Content
		}
	}
	if prov == "" {
		t.Fatal("provision script が無い")
	}
	if strings.Contains(prov, "@AGENT_MOTD@") {
		t.Fatal("motd のプレースホルダが残っている")
	}
	for _, want := range []string{
		"cat > /etc/motd <<'QUAMPSCALE_MOTD_EOF'",
		"quampscale ",
		"https://github.com/nananek/quampscale",
		"PrintMotd yes",
	} {
		if !strings.Contains(prov, want) {
			t.Errorf("provision script に無い: %q", want)
		}
	}
	if strings.Contains(prov, "secret") {
		t.Fatal("motd に bearer の実値が含まれている")
	}
}

func TestRenderMetaData(t *testing.T) {
	got := RenderMetaData("camp", "quampscale-abc")
	if got != "instance-id: quampscale-abc\nlocal-hostname: camp\n" {
		t.Fatalf("meta-data = %q", got)
	}
}

func TestNewInstanceID(t *testing.T) {
	a, b := NewInstanceID(), NewInstanceID()
	if !strings.HasPrefix(a, "quampscale-") || len(a) <= len("quampscale-") || a == b {
		t.Fatalf("instance-id が不正: %q %q", a, b)
	}
}
