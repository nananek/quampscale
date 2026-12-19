//go:build linux

package bearerproxy

import "testing"

func TestSockaddrVMRoundTrip(t *testing.T) {
	sa := encodeSockaddrVM(12345, vmaddrCIDAny)
	if sa[0] != afVSOCK || sa[1] != 0 {
		t.Fatalf("family = %v", sa[:2])
	}
	if got := decodeSockaddrVMPort(sa); got != 12345 {
		t.Fatalf("port = %d", got)
	}
}
