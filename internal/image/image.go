// Package image は Alpine Linux のベース cloud image を取得・検証する。
package image

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	// Version はピン留めした Alpine cloud image のリリース。
	Version = "3.25.1"
	// Filename は公式 cloud image のファイル名。
	Filename = "alpine-3.25.1-x86_64-cloudinit-r0.qcow2"
	// URL は公式 cloud image の取得先。
	URL = "https://cdn.alpinelinux.org/v3.25/releases/cloud/" + Filename
	// SHA512 は上の URL の公式 sha512。
	SHA512 = "4d63904efaf98fa2ac46b15a5ba5260e961e8638c328705ff410aa7246211d4c68c91b736d2a442b562cf3521ea7428b107a08d97b7de60db2610db8fd5bf641"

	downloadTimeout = 10 * time.Minute
)

// CacheDir はベースイメージのキャッシュ先 (~/.cache/quampscale) を返す。
func CacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("キャッシュディレクトリを決められない: %w", err)
	}
	return filepath.Join(base, "quampscale"), nil
}

// Ensure は override が指定されていればそのパスを、なければキャッシュに
// 検証済みのベースイメージを用意してパスを返す。logf は進捗表示用。
func Ensure(ctx context.Context, override string, logf func(string, ...any)) (string, error) {
	if override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			return "", err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Errorf("ベースイメージを読めない: %w", err)
		}
		if st.IsDir() {
			return "", fmt.Errorf("ベースイメージがディレクトリ: %s", abs)
		}
		return abs, nil
	}

	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("キャッシュディレクトリを作れない: %w", err)
	}
	path := filepath.Join(dir, Filename)
	if _, err := os.Stat(path); err == nil {
		ok, err := VerifyFile(path, SHA512)
		if err == nil && ok {
			return path, nil
		}
		logf("キャッシュ済みのベースイメージが検証できないので取得し直す: %s", path)
		_ = os.Remove(path)
	}
	if logf != nil {
		logf("Alpine %s cloud image を取得する: %s", Version, URL)
	}
	if err := download(ctx, path); err != nil {
		return "", err
	}
	return path, nil
}

// VerifyFile は path の sha512 が want (16進) と一致するかを返す。
func VerifyFile(path, want string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	got := hex.EncodeToString(h.Sum(nil))
	return got == want, nil
}

func download(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "quampscale")
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("ベースイメージを取得できない: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ベースイメージの取得に失敗: %s", resp.Status)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".alpine-*.tmp")
	if err != nil {
		return fmt.Errorf("一時ファイルを作れない: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha512.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return fmt.Errorf("ベースイメージを書き込めない: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != SHA512 {
		return fmt.Errorf("ベースイメージの sha512 が一致しない: got %s", got)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("ベースイメージを配置できない: %w", err)
	}
	return nil
}
