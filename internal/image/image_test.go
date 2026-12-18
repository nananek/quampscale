package image

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512([]byte("hello"))
	if ok, err := VerifyFile(p, hex.EncodeToString(sum[:])); err != nil || !ok {
		t.Fatalf("一致を期待した: ok=%v err=%v", ok, err)
	}
	if ok, err := VerifyFile(p, "00"); err != nil || ok {
		t.Fatalf("不一致を期待した: ok=%v err=%v", ok, err)
	}
	if _, err := VerifyFile(filepath.Join(dir, "missing"), "00"); err == nil {
		t.Fatal("存在しないファイルでエラーを期待した")
	}
}

func TestEnsureOverride(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "base.qcow2")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Ensure(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != p {
		t.Fatalf("got %q want %q", got, p)
	}
	if _, err := Ensure(context.Background(), filepath.Join(dir, "missing"), nil); err == nil {
		t.Fatal("存在しない override でエラーを期待した")
	}
	if _, err := Ensure(context.Background(), dir, nil); err == nil {
		t.Fatal("ディレクトリ override でエラーを期待した")
	}
}
