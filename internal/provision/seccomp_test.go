package provision

import (
	"encoding/binary"
	"testing"
)

func evalAgentFilter(t *testing.T, raw []byte, nr, arch, arg0 uint32) uint32 {
	t.Helper()
	if len(raw)%8 != 0 {
		t.Fatalf("フィルタ長が 8 の倍数ではない: %d", len(raw))
	}
	ins := make([]sockFilter, len(raw)/8)
	for i := range ins {
		b := raw[i*8 : i*8+8]
		ins[i] = sockFilter{
			Code: binary.LittleEndian.Uint16(b[0:2]),
			JT:   b[2],
			JF:   b[3],
			K:    binary.LittleEndian.Uint32(b[4:8]),
		}
	}
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[seccompDataNr:], nr)
	binary.LittleEndian.PutUint32(data[seccompDataArch:], arch)
	binary.LittleEndian.PutUint32(data[seccompDataArgs0:], arg0)
	var a uint32
	pc := 0
	for pc < len(ins) {
		in := ins[pc]
		switch in.Code {
		case bpfLDWAbs:
			a = binary.LittleEndian.Uint32(data[in.K:])
			pc++
		case bpfJMPJEQK:
			if a == in.K {
				pc += 1 + int(in.JT)
			} else {
				pc += 1 + int(in.JF)
			}
		case bpfJMPJGEK:
			if a >= in.K {
				pc += 1 + int(in.JT)
			} else {
				pc += 1 + int(in.JF)
			}
		case bpfRETK:
			return in.K
		default:
			t.Fatalf("未知の BPF 命令: 0x%x", in.Code)
		}
	}
	t.Fatal("フィルタが return せず終了した")
	return 0
}

func TestAgentSeccompFilter(t *testing.T) {
	raw := agentSeccompFilter()
	deny := uint32(seccompRetErrno | errnoEPERM)
	cases := []struct {
		name string
		nr   uint32
		arch uint32
		arg0 uint32
		want uint32
	}{
		{"af_vsock を拒否", sysSocket, auditArchX86_64, afVSOCK, deny},
		{"af_inet は許可", sysSocket, auditArchX86_64, 2, seccompRetAllow},
		{"af_unix は許可", sysSocket, auditArchX86_64, 1, seccompRetAllow},
		{"通常 syscall は許可", 257 /* openat */, auditArchX86_64, 0, seccompRetAllow},
		{"mount を拒否", 165, auditArchX86_64, 0, deny},
		{"io_uring_setup を拒否", 425, auditArchX86_64, 0, deny},
		{"x32 ABI を拒否", x32SyscallBit | sysSocket, auditArchX86_64, afVSOCK, deny},
		{"32bit ABI を kill", sysSocket, 0x40000003, afVSOCK, seccompRetKillProcess},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := evalAgentFilter(t, raw, tc.nr, tc.arch, tc.arg0); got != tc.want {
				t.Fatalf("ret = 0x%x (want 0x%x)", got, tc.want)
			}
		})
	}
}
