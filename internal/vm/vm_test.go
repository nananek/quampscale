package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQemuArgv(t *testing.T) {
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Skip("/dev/kvm が無い")
	}
	argv, err := QemuArgv(QemuOpts{
		Disk: "/tmp/disk.qcow2", Seed: "/tmp/seed.iso", CPUs: 2, MemMiB: 2048,
		Mounts: []Mount{
			{Path: "/srv/quampscale/share", Tag: MountTag(0)},
			{Path: "/srv/quampscale/ro,comma", Tag: MountTag(1), ReadOnly: true},
		},
		VsockGuestCID: 42,
	})
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "qemu-system-x86_64" {
		t.Fatalf("argv[0] = %q", argv[0])
	}
	joined := ""
	for _, a := range argv {
		joined += a + " "
	}
	for _, want := range []string{
		"accel=kvm", "-serial stdio", "-display none", "-monitor none",
		"file=/tmp/disk.qcow2", "file=/tmp/seed.iso", "-sandbox on",
		"id=quampscale0,path=/srv/quampscale/share,security_model=mapped-xattr",
		"id=quampscale1,path=/srv/quampscale/ro,,comma,security_model=mapped-xattr,readonly=on",
		"virtio-9p-pci,fsdev=quampscale0,mount_tag=quampscale0",
		"virtio-9p-pci,fsdev=quampscale1,mount_tag=quampscale1",
		"vhost-vsock-pci,guest-cid=42",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv に %q が無い: %s", want, joined)
		}
	}
}

func TestQemuArgvWithoutVsock(t *testing.T) {
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Skip("/dev/kvm が無い")
	}
	argv, err := QemuArgv(QemuOpts{Disk: "/tmp/disk.qcow2", Seed: "/tmp/seed.iso", CPUs: 1, MemMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range argv {
		if strings.Contains(a, "vhost-vsock") {
			t.Fatalf("VsockGuestCID=0 なのに vsock device が入っている: %v", argv)
		}
	}
}

func TestMakeOverlay(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img が無い")
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2", base, "16M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v: %s", err, out)
	}
	overlay := filepath.Join(dir, "overlay.qcow2")
	if err := MakeOverlay(base, overlay, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(overlay); err != nil {
		t.Fatal(err)
	}
}

func TestMakeSeed(t *testing.T) {
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso が無い")
	}
	dir := t.TempDir()
	iso, err := MakeSeed(dir, "#cloud-config\n", "instance-id: x\n")
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(iso)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() == 0 {
		t.Fatal("seed.iso が空")
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("seed.iso の権限が緩い: %o", st.Mode().Perm())
	}
}
