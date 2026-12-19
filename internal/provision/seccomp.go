package provision

import "encoding/binary"

const (
	seccompDataNr    = 0
	seccompDataArch  = 4
	seccompDataArgs0 = 16

	auditArchX86_64 = 0xc000003e
	// x32 ABI は arch が x86_64 と同じで syscall 番号に 0x40000000 が立つ。
	x32SyscallBit = 0x40000000

	seccompRetKillProcess = 0x80000000
	seccompRetAllow       = 0x7fff0000
	seccompRetErrno       = 0x00050000
	errnoEPERM            = 1

	bpfLDWAbs  = 0x20
	bpfJMPJEQK = 0x15
	bpfJMPJGEK = 0x35
	bpfRETK    = 0x06

	sysSocket = 41
	afVSOCK   = 40
)

type sockFilter struct {
	Code uint16
	JT   uint8
	JF   uint8
	K    uint32
}

// agentDeniedSyscalls は agent に不要で、非 root でもカーネルの攻撃面を広げる
// syscall や権限昇格を助ける syscall。AF_VSOCK は nftables で止められないので
// socket の引数を見て別途拒否する。
var agentDeniedSyscalls = []uint32{
	155, // pivot_root
	161, // chroot
	165, // mount
	166, // umount2
	167, // swapon
	168, // swapoff
	169, // reboot
	175, // init_module
	176, // delete_module
	179, // quotactl
	246, // kexec_load
	248, // add_key
	249, // request_key
	250, // keyctl
	272, // unshare
	298, // perf_event_open
	308, // setns
	313, // finit_module
	320, // kexec_file_load
	321, // bpf
	323, // userfaultfd
	425, // io_uring_setup
	426, // io_uring_enter
	427, // io_uring_register
	428, // open_tree
	429, // move_mount
	430, // fsopen
	431, // fsconfig
	432, // fsmount
	433, // fspick
	442, // mount_setattr
	443, // quotactl_fd
}

// agentSeccompFilter は agent のプロセスに適用する x86_64 用の seccomp BPF を返す。
// 許可リストではなく拒否リストで、x86_64 以外の ABI は kill、socket(AF_VSOCK) と
// agentDeniedSyscalls は EPERM、それ以外は許可する。
func agentSeccompFilter() []byte {
	ins := make([]sockFilter, 0, 16+2*len(agentDeniedSyscalls))
	add := func(code uint16, jt, jf uint8, k uint32) {
		ins = append(ins, sockFilter{Code: code, JT: jt, JF: jf, K: k})
	}
	retErrno := uint32(seccompRetErrno | errnoEPERM)

	add(bpfLDWAbs, 0, 0, seccompDataArch)
	add(bpfJMPJEQK, 1, 0, auditArchX86_64)
	add(bpfRETK, 0, 0, seccompRetKillProcess)
	add(bpfLDWAbs, 0, 0, seccompDataNr)
	add(bpfJMPJGEK, 0, 1, x32SyscallBit)
	add(bpfRETK, 0, 0, retErrno)
	// socket(2) だけは第 1 引数 (domain) が AF_VSOCK かを見る。
	add(bpfJMPJEQK, 0, 3, sysSocket)
	add(bpfLDWAbs, 0, 0, seccompDataArgs0)
	add(bpfJMPJEQK, 0, 1, afVSOCK)
	add(bpfRETK, 0, 0, retErrno)
	for _, nr := range agentDeniedSyscalls {
		add(bpfJMPJEQK, 0, 1, nr)
		add(bpfRETK, 0, 0, retErrno)
	}
	add(bpfRETK, 0, 0, seccompRetAllow)

	out := make([]byte, 0, 8*len(ins))
	for _, in := range ins {
		var b [8]byte
		binary.LittleEndian.PutUint16(b[0:2], in.Code)
		b[2] = in.JT
		b[3] = in.JF
		binary.LittleEndian.PutUint32(b[4:8], in.K)
		out = append(out, b[:]...)
	}
	return out
}
