// Package config は quampscale の設定ファイル (conf.yml) を読む。
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	DefaultHostname  = "quampscale"
	DefaultCPUs      = 2
	DefaultMemoryMiB = 2048
	DefaultDiskGiB   = 10
)

var (
	hostnameRE   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	tagRE        = regexp.MustCompile(`^tag:[a-z0-9][a-z0-9-]*$`)
	bearerNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// Strings は YAML で文字列 1 つまたは文字列のリストのどちらも受け付ける。
type Strings []string

// UnmarshalYAML は scalar と sequence の両方を受け付ける。
func (s *Strings) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var v string
		if err := node.Decode(&v); err != nil {
			return err
		}
		*s = []string{v}
	case yaml.SequenceNode:
		var v []string
		if err := node.Decode(&v); err != nil {
			return err
		}
		*s = v
	default:
		return fmt.Errorf("文字列 1 つか文字列のリストで書く")
	}
	return nil
}

// Mount はホストのディレクトリを 9p で VM にマウントする設定 1 件。
// YAML では {source, target, read_only} のマップか、
// "source:target[:ro|:rw]" の短縮記法を受け付ける。
type Mount struct {
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only"`
}

// UnmarshalYAML はマップと docker-compose 風の短縮記法を受け付ける。
func (m *Mount) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var s string
		if err := node.Decode(&s); err != nil {
			return err
		}
		return m.parseShort(s)
	case yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			k := node.Content[i].Value
			v := node.Content[i+1]
			switch k {
			case "source":
				if err := v.Decode(&m.Source); err != nil {
					return err
				}
			case "target":
				if err := v.Decode(&m.Target); err != nil {
					return err
				}
			case "read_only":
				if err := v.Decode(&m.ReadOnly); err != nil {
					return err
				}
			default:
				return fmt.Errorf("mounts に未知のフィールド: %q", k)
			}
		}
		return nil
	default:
		return fmt.Errorf("mounts はマップか \"source:target[:ro]\" の文字列で書く")
	}
}

func (m *Mount) parseShort(s string) error {
	parts := strings.Split(s, ":")
	switch len(parts) {
	case 2:
		m.Source, m.Target = parts[0], parts[1]
	case 3:
		m.Source, m.Target = parts[0], parts[1]
		switch parts[2] {
		case "ro":
			m.ReadOnly = true
		case "rw":
			m.ReadOnly = false
		default:
			return fmt.Errorf("マウントのオプションは ro か rw: %q", parts[2])
		}
	default:
		return fmt.Errorf("マウントは source:target[:ro|:rw] の形式: %q", s)
	}
	return nil
}

// BearerProxy はホスト側プロキシで実 bearer に置き換えるサイト 1 件。
// Target は唯一の上流オリジン (scheme://host[:port][/base]) で、これ以外へは転送しない。
type BearerProxy struct {
	Name   string `yaml:"name"`
	Target string `yaml:"target"`
	Bearer string `yaml:"bearer"`
}

// Config は conf.yml の中身。
type Config struct {
	Hostname            string  `yaml:"hostname"`
	AgentAuthorizedKeys Strings `yaml:"agent_authorized_keys"`
	TSAuthKey           string  `yaml:"ts_authkey"`
	TSTags              Strings `yaml:"ts_tags"`
	CPUs                int     `yaml:"cpus"`
	MemoryMiB           int     `yaml:"memory_mib"`
	DiskGiB             int     `yaml:"disk_gib"`
	// Mounts はホストのディレクトリを 9p でゲストにマウントする (docker-compose の volumes 風)。
	Mounts []Mount `yaml:"mounts"`
	// InitScripts は初回起動時に agent ユーザーとして実行する bash の断片。
	InitScripts []string `yaml:"init_scripts"`
	// BearerProxies はホスト側プロキシで実 bearer を差し替える許可サイトのリスト。
	// bearer の実値はゲストの cloud-init には渡しない。
	BearerProxies []BearerProxy `yaml:"bearer_proxies"`
}

// Load は conf.yml を読んで検証し、既定値を埋めた Config を返す。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("設定ファイルを読めない: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("%s: 設定が 1 つの YAML 文書ではない", path)
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	absConf, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := c.resolveMounts(filepath.Dir(absConf)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	c.Hostname = strings.ToLower(strings.TrimSpace(c.Hostname))
	if c.Hostname == "" {
		c.Hostname = DefaultHostname
	}
	if c.CPUs == 0 {
		c.CPUs = DefaultCPUs
	}
	if c.MemoryMiB == 0 {
		c.MemoryMiB = DefaultMemoryMiB
	}
	if c.DiskGiB == 0 {
		c.DiskGiB = DefaultDiskGiB
	}
	c.TSAuthKey = strings.TrimSpace(c.TSAuthKey)
	for i := range c.AgentAuthorizedKeys {
		c.AgentAuthorizedKeys[i] = strings.TrimSpace(c.AgentAuthorizedKeys[i])
	}
	for i := range c.TSTags {
		c.TSTags[i] = strings.TrimSpace(c.TSTags[i])
	}
	for i := range c.BearerProxies {
		c.BearerProxies[i].Name = strings.TrimSpace(c.BearerProxies[i].Name)
		c.BearerProxies[i].Target = strings.TrimSpace(c.BearerProxies[i].Target)
	}
}

// Validate は設定値を検査する。
func (c *Config) Validate() error {
	if !hostnameRE.MatchString(c.Hostname) {
		return fmt.Errorf("hostname が DNS のラベルとして不正: %q", c.Hostname)
	}
	if len(c.AgentAuthorizedKeys) == 0 {
		return errors.New("agent_authorized_keys に agent ユーザーの公開鍵を 1 つ以上書く")
	}
	for i, key := range c.AgentAuthorizedKeys {
		if err := validateAuthorizedKey(key); err != nil {
			return fmt.Errorf("agent_authorized_keys[%d]: %w", i, err)
		}
	}
	if c.TSAuthKey != "" {
		if !strings.HasPrefix(c.TSAuthKey, "tskey-") {
			return errors.New("ts_authkey は tskey- で始まる Tailscale auth key")
		}
		for _, r := range c.TSAuthKey {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
				return errors.New("ts_authkey に使える文字は英数字・-・_ だけ")
			}
		}
	}
	seenTags := map[string]bool{}
	for i, tag := range c.TSTags {
		if !tagRE.MatchString(tag) {
			return fmt.Errorf("ts_tags[%d] が tag:name の形式でない: %q", i, tag)
		}
		if seenTags[tag] {
			return fmt.Errorf("ts_tags が重複している: %q", tag)
		}
		seenTags[tag] = true
	}
	if c.CPUs < 1 || c.CPUs > 128 {
		return fmt.Errorf("cpus は 1-128 の範囲: %d", c.CPUs)
	}
	if c.MemoryMiB < 256 || c.MemoryMiB > 1<<20 {
		return fmt.Errorf("memory_mib は 256-1048576 の範囲: %d", c.MemoryMiB)
	}
	if c.DiskGiB < 1 || c.DiskGiB > 4096 {
		return fmt.Errorf("disk_gib は 1-4096 の範囲: %d", c.DiskGiB)
	}
	seenProxies := map[string]bool{}
	for i, p := range c.BearerProxies {
		if !bearerNameRE.MatchString(p.Name) {
			return fmt.Errorf("bearer_proxies[%d].name が不正 (英小文字・数字・ハイフン 1-32 文字): %q", i, p.Name)
		}
		if seenProxies[p.Name] {
			return fmt.Errorf("bearer_proxies の name が重複している: %q", p.Name)
		}
		seenProxies[p.Name] = true
		if err := validateBearerProxyTarget(p.Target); err != nil {
			return fmt.Errorf("bearer_proxies[%d].target: %w", i, err)
		}
		if p.Bearer == "" {
			return fmt.Errorf("bearer_proxies[%d].bearer が空", i)
		}
		for _, r := range p.Bearer {
			if r < 0x21 || r > 0x7e {
				return fmt.Errorf("bearer_proxies[%d].bearer に使える文字は表示可能な ASCII (空白なし) だけ", i)
			}
		}
	}
	return nil
}

func validateBearerProxyTarget(raw string) error {
	if raw == "" {
		return errors.New("空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("URL として読めない: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return errors.New("scheme は http か https")
	}
	if u.Opaque != "" || u.User != nil || u.Hostname() == "" {
		return errors.New("scheme://host[:port][/base] の形式で書く")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("target にクエリやフラグメントは書けない")
	}
	if u.Path != "" && u.Path != "/" {
		for _, seg := range strings.Split(u.Path, "/") {
			if seg == ".." || seg == "." {
				return errors.New("target のパスに . や .. は書けない")
			}
		}
	}
	return nil
}

// resolveMounts はマウント元の相対パスと ~ を解決し、存在・重複を検査する。
func (c *Config) resolveMounts(confDir string) error {
	seen := map[string]bool{}
	for i := range c.Mounts {
		m := &c.Mounts[i]
		src, err := resolveSource(m.Source, confDir)
		if err != nil {
			return fmt.Errorf("mounts[%d].source: %w", i, err)
		}
		st, err := os.Stat(src)
		if err != nil {
			return fmt.Errorf("mounts[%d].source を読めない: %w", i, err)
		}
		if !st.IsDir() {
			return fmt.Errorf("mounts[%d].source がディレクトリではない: %s", i, src)
		}
		m.Source = src
		if m.Target == "" {
			return fmt.Errorf("mounts[%d].target が空", i)
		}
		if !filepath.IsAbs(m.Target) {
			return fmt.Errorf("mounts[%d].target は絶対パスで書く: %q", i, m.Target)
		}
		m.Target = filepath.Clean(m.Target)
		if m.Target == "/" {
			return fmt.Errorf("mounts[%d].target に / は指定できない", i)
		}
		for _, p := range []string{m.Source, m.Target} {
			for _, r := range p {
				if r < 0x20 || r == 0x7f {
					return fmt.Errorf("mounts[%d] のパスに制御文字を含めない", i)
				}
			}
		}
		if seen[m.Target] {
			return fmt.Errorf("mounts の target が重複している: %s", m.Target)
		}
		seen[m.Target] = true
	}
	for i, s := range c.InitScripts {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("init_scripts[%d] が空", i)
		}
	}
	return nil
}

func resolveSource(src, confDir string) (string, error) {
	if strings.TrimSpace(src) == "" {
		return "", errors.New("空")
	}
	if src == "~" || strings.HasPrefix(src, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		src = filepath.Join(home, strings.TrimPrefix(src, "~"))
	}
	if !filepath.IsAbs(src) {
		src = filepath.Join(confDir, src)
	}
	return filepath.Clean(src), nil
}

func validateAuthorizedKey(key string) error {
	if key == "" {
		return errors.New("空の公開鍵")
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			return errors.New("公開鍵に改行や制御文字を含めない")
		}
	}
	fields := strings.Fields(key)
	if len(fields) < 2 {
		return errors.New("ssh-... <base64> [comment] の形式でない")
	}
	typ := fields[0]
	if !strings.HasPrefix(typ, "ssh-") && !strings.HasPrefix(typ, "ecdsa-") && !strings.HasPrefix(typ, "sk-") {
		return fmt.Errorf("未知の公開鍵タイプ: %q", typ)
	}
	return nil
}
