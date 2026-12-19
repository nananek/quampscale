// quampscale は Alpine Linux の cloud image を QEMU/KVM で起動し、
// Tailscale に参加する使い捨ての「キャンプ」VM を作る。
//
// 使い方: quampscale [flags] conf.yml
package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nananek/quampscale/internal/bearerproxy"
	"github.com/nananek/quampscale/internal/config"
	"github.com/nananek/quampscale/internal/image"
	"github.com/nananek/quampscale/internal/provision"
	"github.com/nananek/quampscale/internal/vm"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("quampscale: ")

	fs := flag.NewFlagSet("quampscale", flag.ExitOnError)
	imagePath := fs.String("image", os.Getenv("QUAMPSCALE_IMAGE"), "ベースの Alpine cloud image (qcow2)。未指定なら検証済みイメージを ~/.cache/quampscale に取得する")
	keep := fs.Bool("keep", false, "終了後も実行ディレクトリ (seed ISO / overlay) を残す")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "使い方: quampscale [flags] conf.yml\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(os.Args[1:])
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}

	if err := run(fs.Arg(0), *imagePath, *keep); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(confPath, imageOverride string, keep bool) error {
	cfg, err := config.Load(confPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	base, err := image.Ensure(ctx, imageOverride, log.Printf)
	if err != nil {
		return err
	}

	var proxySrv *bearerproxy.Server
	var proxyPort, guestCID uint32
	if len(cfg.BearerProxies) > 0 {
		sites := make([]bearerproxy.Site, len(cfg.BearerProxies))
		for i, p := range cfg.BearerProxies {
			sites[i] = bearerproxy.Site{Name: p.Name, Target: p.Target, Bearer: p.Bearer}
		}
		guestCID, err = randomGuestCID()
		if err != nil {
			return err
		}
		proxySrv, err = bearerproxy.Start(sites, guestCID)
		if err != nil {
			return fmt.Errorf("Bearer プロキシを起動できない: %w", err)
		}
		defer proxySrv.Close()
		proxyPort = proxySrv.Port()
		log.Printf("Bearer プロキシを vsock で起動する (port %d)", proxyPort)
	}

	runDir, err := os.MkdirTemp("", "quampscale-*")
	if err != nil {
		return fmt.Errorf("実行ディレクトリを作れない: %w", err)
	}
	if err := os.Chmod(runDir, 0o700); err != nil {
		return err
	}
	if keep {
		log.Printf("実行ディレクトリを残す: %s", runDir)
	} else {
		defer os.RemoveAll(runDir)
	}

	overlay := filepath.Join(runDir, "overlay.qcow2")
	if err := vm.MakeOverlay(base, overlay, cfg.DiskGiB); err != nil {
		return err
	}
	userData, err := provision.RenderUserDataWithOptions(cfg, provision.UserDataOptions{
		BearerProxyPort: proxyPort,
	})
	if err != nil {
		return err
	}
	metaData := provision.RenderMetaData(cfg.Hostname, provision.NewInstanceID())
	seed, err := vm.MakeSeed(runDir, userData, metaData)
	if err != nil {
		return err
	}
	mounts := make([]vm.Mount, len(cfg.Mounts))
	for i, m := range cfg.Mounts {
		mounts[i] = vm.Mount{Path: m.Source, Tag: vm.MountTag(i), ReadOnly: m.ReadOnly}
	}
	argv, err := vm.QemuArgv(vm.QemuOpts{
		Disk:          overlay,
		Seed:          seed,
		CPUs:          cfg.CPUs,
		MemMiB:        cfg.MemoryMiB,
		Mounts:        mounts,
		VsockGuestCID: guestCID,
	})
	if err != nil {
		return err
	}

	log.Printf("%s を起動する (終了は Ctrl-C)", cfg.Hostname)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("qemu: %w", err)
	}
	return nil
}

func randomGuestCID() (uint32, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, fmt.Errorf("vsock の guest CID を作れない: %w", err)
	}
	const minCID, maxCID = 3, 0x3fffffff
	return minCID + binary.LittleEndian.Uint32(b[:])%(maxCID-minCID+1), nil
}
