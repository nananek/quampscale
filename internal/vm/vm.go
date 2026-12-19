// Package vm は QEMU VM の起動に必要な部品 (overlay・cloud-init seed・qemu 引数) をまとめる。
package vm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// MakeOverlay は base を backing file とする qcow2 差分を作り、diskGiB まで広げる。
func MakeOverlay(base, overlay string, diskGiB int) error {
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2",
		"-b", baseAbs, "-F", "qcow2", overlay).CombinedOutput()
	if err != nil {
		return fmt.Errorf("overlay 作成に失敗: %v: %s", err, strings.TrimSpace(string(out)))
	}
	out, err = exec.Command("qemu-img", "resize", overlay, fmt.Sprintf("%dG", diskGiB)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("overlay のサイズ変更に失敗: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// MakeSeed は NoCloud の seed ISO を dir に作り、そのパスを返す。
func MakeSeed(dir, userData, metaData string) (string, error) {
	seedDir := filepath.Join(dir, "seed")
	if err := os.MkdirAll(seedDir, 0o700); err != nil {
		return "", err
	}
	userPath := filepath.Join(seedDir, "user-data")
	metaPath := filepath.Join(seedDir, "meta-data")
	if err := os.WriteFile(userPath, []byte(userData), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(metaPath, []byte(metaData), 0o600); err != nil {
		return "", err
	}
	iso := filepath.Join(dir, "seed.iso")
	args := []string{"-as", "mkisofs", "-quiet", "-output", iso, "-volid", "cidata", "-joliet", "-rock",
		"-graft-points", "user-data=" + userPath, "meta-data=" + metaPath}
	out, err := exec.Command("xorriso", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("seed ISO 作成に失敗: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if err := os.Chmod(iso, 0o600); err != nil {
		return "", err
	}
	return iso, nil
}

// Mount は 9p でゲストに公開するホストディレクトリ 1 件。
type Mount struct {
	Path     string
	Tag      string
	ReadOnly bool
}

// MountTag は 0 番目のマウントの 9p mount_tag を返す。
func MountTag(i int) string {
	return fmt.Sprintf("quampscale%d", i)
}

// QemuOpts は QEMU の起動パラメータ。
type QemuOpts struct {
	Disk   string
	Seed   string
	CPUs   int
	MemMiB int
	Mounts []Mount
	// VsockGuestCID が 0 でなければ virtio-vsock デバイスを追加する。
	VsockGuestCID uint32
}

// QemuArgv は quampscale の QEMU 引数を返す。
func QemuArgv(o QemuOpts) ([]string, error) {
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return nil, fmt.Errorf("KVM (/dev/kvm) が必要: %w", err)
	}
	if o.CPUs < 1 || o.MemMiB < 1 {
		return nil, fmt.Errorf("cpus / memory_mib が不正")
	}
	argv := []string{
		"qemu-system-x86_64",
		"-machine", "q35,accel=kvm",
		"-cpu", "host,-svm,-vmx",
		"-smp", strconv.Itoa(o.CPUs),
		"-m", strconv.Itoa(o.MemMiB),
		"-display", "none",
		"-serial", "stdio",
		"-monitor", "none",
		"-no-reboot",
		"-drive", "file=" + o.Disk + ",if=none,id=root,format=qcow2,discard=unmap",
		"-device", "virtio-blk-pci,drive=root,bootindex=0",
		"-drive", "file=" + o.Seed + ",if=virtio,format=raw,readonly=on",
		"-netdev", "user,id=n0",
		"-device", "virtio-net-pci,netdev=n0",
		"-device", "virtio-rng-pci",
	}
	if o.VsockGuestCID != 0 {
		argv = append(argv, "-device", fmt.Sprintf("vhost-vsock-pci,guest-cid=%d", o.VsockGuestCID))
	}
	for _, m := range o.Mounts {
		path := strings.ReplaceAll(m.Path, ",", ",,")
		fsdev := fmt.Sprintf("local,id=%s,path=%s,security_model=mapped-xattr", m.Tag, path)
		if m.ReadOnly {
			fsdev += ",readonly=on"
		}
		argv = append(argv,
			"-fsdev", fsdev,
			"-device", fmt.Sprintf("virtio-9p-pci,fsdev=%s,mount_tag=%s", m.Tag, m.Tag),
		)
	}
	argv = append(argv, "-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny")
	return argv, nil
}
