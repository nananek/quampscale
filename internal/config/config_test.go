package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample agent@example"

func writeConf(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "conf.yml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDefaultsAndList(t *testing.T) {
	c, err := Load(writeConf(t, "agent_authorized_keys:\n  - "+testKey+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Hostname != DefaultHostname || c.CPUs != DefaultCPUs || c.MemoryMiB != DefaultMemoryMiB || c.DiskGiB != DefaultDiskGiB {
		t.Fatalf("既定値が入っていない: %+v", c)
	}
	if len(c.AgentAuthorizedKeys) != 1 || c.AgentAuthorizedKeys[0] != testKey {
		t.Fatalf("鍵が読めていない: %+v", c.AgentAuthorizedKeys)
	}
}

func TestLoadScalarKeyAndNormalizesHostname(t *testing.T) {
	c, err := Load(writeConf(t, "hostname: Camp-Test\nagent_authorized_keys: \""+testKey+"\"\nts_authkey: tskey-auth-abc_123\nts_tags:\n  - tag:example\n  - tag:camp-1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Hostname != "camp-test" {
		t.Fatalf("hostname = %q", c.Hostname)
	}
	if len(c.AgentAuthorizedKeys) != 1 || c.TSAuthKey != "tskey-auth-abc_123" {
		t.Fatalf("設定が読めていない: %+v", c)
	}
	if len(c.TSTags) != 2 || c.TSTags[0] != "tag:example" || c.TSTags[1] != "tag:camp-1" {
		t.Fatalf("ts_tags が読めていない: %+v", c.TSTags)
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"鍵なし":                 "hostname: camp\n",
		"空の鍵":                 "agent_authorized_keys:\n  - \"\"\n",
		"鍵のタイプ不正":             "agent_authorized_keys:\n  - \"notakey\"\n",
		"鍵に制御文字":              "agent_authorized_keys:\n  - \"ssh-ed25519 AAAA\\u0007\"\n",
		"未知のフィールド":            "agent_authorized_keys:\n  - " + testKey + "\nunknown: 1\n",
		"authkey の prefix 不正": "agent_authorized_keys:\n  - " + testKey + "\nts_authkey: abc\n",
		"authkey の文字不正":       "agent_authorized_keys:\n  - " + testKey + "\nts_authkey: \"tskey-a\\\"b\"\n",
		"hostname 不正":         "hostname: \"bad_host\"\nagent_authorized_keys:\n  - " + testKey + "\n",
		"cpus 不正":             "agent_authorized_keys:\n  - " + testKey + "\ncpus: 999\n",
		"2 文書":                "agent_authorized_keys:\n  - " + testKey + "\n---\nhostname: x\n",
		"tag の形式不正":           "agent_authorized_keys:\n  - " + testKey + "\nts_tags:\n  - example\n",
		"tag 重複":              "agent_authorized_keys:\n  - " + testKey + "\nts_tags:\n  - tag:a\n  - tag:a\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConf(t, body)); err == nil {
				t.Fatalf("エラーを期待した: %s", body)
			}
		})
	}
}

func TestLoadMountsAndInitScripts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "conf.yml")
	body := "agent_authorized_keys:\n  - " + testKey + `
mounts:
  - source: ./share
    target: /home/agent/share
  - ./ro:/home/agent/ro:ro
init_scripts:
  - |
    echo hello
`
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(conf)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Mounts) != 2 {
		t.Fatalf("mounts = %d", len(c.Mounts))
	}
	if c.Mounts[0].Source != filepath.Join(dir, "share") || c.Mounts[0].Target != "/home/agent/share" || c.Mounts[0].ReadOnly {
		t.Fatalf("mount[0] = %+v", c.Mounts[0])
	}
	if c.Mounts[1].Source != filepath.Join(dir, "ro") || c.Mounts[1].Target != "/home/agent/ro" || !c.Mounts[1].ReadOnly {
		t.Fatalf("mount[1] = %+v", c.Mounts[1])
	}
	if len(c.InitScripts) != 1 || !strings.Contains(c.InitScripts[0], "echo hello") {
		t.Fatalf("init_scripts = %+v", c.InitScripts)
	}
}

func TestLoadMountErrors(t *testing.T) {
	dir := t.TempDir()
	share := filepath.Join(dir, "share")
	if err := os.Mkdir(share, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"source が無い":     "mounts:\n  - source: ./missing\n    target: /home/agent/x\n",
		"target が相対":     "mounts:\n  - source: ./share\n    target: relative\n",
		"target が /":     "mounts:\n  - source: ./share\n    target: /\n",
		"target 重複":      "mounts:\n  - ./share:/home/agent/x\n  - ./share:/home/agent/x\n",
		"未知のフィールド":       "mounts:\n  - source: ./share\n    target: /home/agent/x\n    bogus: 1\n",
		"短縮記法の不正":        "mounts:\n  - ./share:/home/agent/x:rx\n",
		"空の init_script": "init_scripts:\n  - \"  \"\n",
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			conf := filepath.Join(dir, "conf.yml")
			body := "agent_authorized_keys:\n  - " + testKey + "\n" + m
			if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(conf); err == nil {
				t.Fatalf("エラーを期待した:\n%s", body)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load("/nonexistent/quampscale-conf.yml"); err == nil || !strings.Contains(err.Error(), "読めない") {
		t.Fatalf("想定外のエラー: %v", err)
	}
}

func TestLoadBearerProxies(t *testing.T) {
	body := "agent_authorized_keys:\n  - " + testKey + `
bearer_proxies:
  - name: example
    target: https://api.example.com
    bearer: token-123
  - name: local
    target: http://127.0.0.1:8080/api
    bearer: abc_def-456
  - name: open
    target: https://public.example.com
`
	c, err := Load(writeConf(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.BearerProxies) != 3 {
		t.Fatalf("bearer_proxies = %+v", c.BearerProxies)
	}
	if c.BearerProxies[0].Name != "example" || c.BearerProxies[0].Target != "https://api.example.com" || c.BearerProxies[0].Bearer != "token-123" {
		t.Fatalf("bearer_proxies[0] = %+v", c.BearerProxies[0])
	}
	if c.BearerProxies[1].Name != "local" || c.BearerProxies[1].Target != "http://127.0.0.1:8080/api" || c.BearerProxies[1].Bearer != "abc_def-456" {
		t.Fatalf("bearer_proxies[1] = %+v", c.BearerProxies[1])
	}
	if c.BearerProxies[2].Name != "open" || c.BearerProxies[2].Target != "https://public.example.com" || c.BearerProxies[2].Bearer != "" {
		t.Fatalf("bearer_proxies[2] = %+v", c.BearerProxies[2])
	}
}

func TestLoadBearerProxyErrors(t *testing.T) {
	cases := map[string]string{
		"name 不正":     "bearer_proxies:\n  - name: Bad_Name\n    target: https://api.example.com\n    bearer: token\n",
		"name 重複":     "bearer_proxies:\n  - name: a\n    target: https://api.example.com\n    bearer: token1\n  - name: a\n    target: https://api.example.com\n    bearer: token2\n",
		"scheme 不正":   "bearer_proxies:\n  - name: a\n    target: ftp://api.example.com\n    bearer: token\n",
		"host 無し":     "bearer_proxies:\n  - name: a\n    target: https:///path\n    bearer: token\n",
		"userinfo 付き": "bearer_proxies:\n  - name: a\n    target: https://u:p@api.example.com\n    bearer: token\n",
		"query 付き":    "bearer_proxies:\n  - name: a\n    target: https://api.example.com/?x=1\n    bearer: token\n",
		"fragment 付き": "bearer_proxies:\n  - name: a\n    target: https://api.example.com/#frag\n    bearer: token\n",
		"path に ..":   "bearer_proxies:\n  - name: a\n    target: https://api.example.com/a/../b\n    bearer: token\n",
		"bearer 空白":   "bearer_proxies:\n  - name: a\n    target: https://api.example.com\n    bearer: \"has space\"\n",
		"bearer 改行":   "bearer_proxies:\n  - name: a\n    target: https://api.example.com\n    bearer: \"secret-bearer-value\\n\"\n",
		"未知のフィールド":    "bearer_proxies:\n  - name: a\n    target: https://api.example.com\n    bearer: token\n    extra: 1\n",
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			body := "agent_authorized_keys:\n  - " + testKey + "\n" + b
			_, err := Load(writeConf(t, body))
			if err == nil {
				t.Fatalf("エラーを期待した:\n%s", b)
			}
			if strings.Contains(err.Error(), "secret-bearer-value") {
				t.Fatalf("エラーに bearer が入っている: %v", err)
			}
		})
	}
}
