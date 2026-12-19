// Package provision は cloud-init の user-data / meta-data を組み立てる。
package provision

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"text/template"

	"github.com/nananek/quampscale/internal/config"
	"github.com/nananek/quampscale/internal/vm"
)

//go:embed assets/user-data.yaml.tmpl assets/provision.sh
var assets embed.FS

type templateData struct {
	Hostname        string
	Keys            []string
	TSAuthKey       string
	TSTags          string
	ProvisionScript string
	MountScript     string
	InitScript      string
	ProxyPort       uint32
}

// UserDataOptions は conf.yml 以外の実行時に決まる値を渡す。
type UserDataOptions struct {
	// BearerProxyPort が 0 でなければ、ゲストの vsock ブリッジに接続先ポートを設定する。
	BearerProxyPort uint32
}

// RenderUserData は conf.yml から cloud-init の user-data を生成する。
func RenderUserData(cfg *config.Config) (string, error) {
	return RenderUserDataWithOptions(cfg, UserDataOptions{})
}

// RenderUserDataWithOptions は実行時オプション付きで user-data を生成する。
func RenderUserDataWithOptions(cfg *config.Config, opts UserDataOptions) (string, error) {
	provBytes, err := assets.ReadFile("assets/provision.sh")
	if err != nil {
		return "", err
	}
	prov := string(provBytes)
	if !strings.Contains(prov, "@AGENT_SECCOMP_BPF_B64@") {
		return "", fmt.Errorf("provision スクリプトに seccomp フィルタの埋め込み位置が無い")
	}
	prov = strings.Replace(prov, "@AGENT_SECCOMP_BPF_B64@", base64.StdEncoding.EncodeToString(agentSeccompFilter()), 1)
	if !strings.Contains(prov, "@AGENT_MOTD@") {
		return "", fmt.Errorf("provision スクリプトに motd の埋め込み位置が無い")
	}
	prov = strings.Replace(prov, "@AGENT_MOTD@", renderMotd(), 1)
	tmplSrc, err := assets.ReadFile("assets/user-data.yaml.tmpl")
	if err != nil {
		return "", err
	}
	tmpl, err := template.New("user-data").Funcs(template.FuncMap{
		"quote":  func(s string) string { return strconv.Quote(s) },
		"indent": indent,
	}).Parse(string(tmplSrc))
	if err != nil {
		return "", fmt.Errorf("user-data テンプレートが壊れている: %w", err)
	}
	var buf bytes.Buffer
	data := templateData{
		Hostname:        cfg.Hostname,
		Keys:            cfg.AgentAuthorizedKeys,
		TSAuthKey:       cfg.TSAuthKey,
		TSTags:          strings.Join(cfg.TSTags, ","),
		ProvisionScript: strings.TrimRight(string(prov), "\n"),
		MountScript:     renderMountScript(cfg.Mounts),
		InitScript:      renderInitScript(cfg.InitScripts),
		ProxyPort:       opts.BearerProxyPort,
	}
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("user-data を描画できない: %w", err)
	}
	return buf.String(), nil
}

const repoURL = "https://github.com/nananek/quampscale"

// renderMotd は agent が SSH でログインしたときに表示する案内を返す。
func renderMotd() string {
	return formatMotd(buildRevision())
}

func formatMotd(rev string) string {
	return fmt.Sprintf("quampscale %s\n%s", rev, repoURL)
}

// buildRevision はビルド時の VCS リビジョンを返す。
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	var rev string
	var modified bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if rev != "" {
		if len(rev) > 12 {
			rev = rev[:12]
		}
		if modified {
			rev += "-dirty"
		}
		return rev
	}
	if info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "unknown"
}

// renderMountScript はゲスト内で 9p マウントを作るスクリプトを返す。
func renderMountScript(mounts []config.Mount) string {
	if len(mounts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -eu\n")
	for i, m := range mounts {
		opts := "trans=virtio,version=9p2000.L,msize=1048576"
		if m.ReadOnly {
			opts += ",ro"
		}
		fmt.Fprintf(&b, "mkdir -p %s\n", shellQuote(m.Target))
		fmt.Fprintf(&b, "mount -t 9p -o %s %s %s\n",
			shellQuote(opts), shellQuote(vm.MountTag(i)), shellQuote(m.Target))
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderInitScript は init_scripts を agent 用の 1 つの bash スクリプトにまとめる。
func renderInitScript(scripts []string) string {
	if len(scripts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("#!/bin/bash\nset -euo pipefail\n")
	for i, s := range scripts {
		fmt.Fprintf(&b, "\n# --- init_scripts[%d] ---\n", i)
		b.WriteString(strings.TrimRight(s, "\n"))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RenderMetaData は cloud-init の meta-data を返す。
func RenderMetaData(hostname, instanceID string) string {
	return fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", instanceID, hostname)
}

// NewInstanceID は起動ごとの cloud-init instance-id を作る。
func NewInstanceID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "quampscale"
	}
	return "quampscale-" + hex.EncodeToString(b[:])
}

func indent(s string, n int) string {
	pad := strings.Repeat(" ", n)
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		lines[i] = pad + line
	}
	return strings.Join(lines, "\n")
}
